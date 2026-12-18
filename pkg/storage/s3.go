// Package storage provides S3/COS object storage primitives and tenant object
// key layout helpers with pluggable retention guards (zero global DB coupling).
package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// RetentionGuard optionally enforces task retention deadlines before signing
// URLs or mutating workflow-scoped objects.
type RetentionGuard interface {
	// CapPresignTTL caps ttl against the active retention deadline for key.
	CapPresignTTL(ctx context.Context, key string, ttl time.Duration) (time.Duration, error)
	// WithWriteLock executes write while holding a retention-safe lock for key.
	WithWriteLock(ctx context.Context, key string, write func() error) error
}

// ObjectInfo describes a single object returned by List.
type ObjectInfo struct {
	Key          string
	Size         int64
	LastModified time.Time
}

// MultipartPart represents a completed S3 multipart upload part.
type MultipartPart struct {
	Number int
	ETag   string
	Size   int64
}

// S3Client wraps AWS SDK v2 S3 operations (also compatible with Tencent COS).
type S3Client struct {
	taskRetention bool
	bucket        string
	client        *s3.Client
	presign       *s3.PresignClient
	expiry        time.Duration
	guard         RetentionGuard
}

// NewS3Client builds an S3/COS client from StorageConfig and an optional RetentionGuard.
func NewS3Client(ctx context.Context, cfg config.StorageConfig, guard RetentionGuard) (*S3Client, error) {
	options := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.S3Region)}
	if cfg.S3AccessKey != "" {
		options = append(options, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			cfg.S3AccessKey, cfg.S3SecretKey, cfg.S3SessionToken,
		)))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load S3 configuration: %w", err)
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.UsePathStyle = cfg.S3UsePathStyle
		if cfg.S3Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.S3Endpoint)
		}
	})
	presignClient := client
	if cfg.S3PublicEndpoint != "" {
		presignClient = s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.UsePathStyle = cfg.S3UsePathStyle
			o.BaseEndpoint = aws.String(cfg.S3PublicEndpoint)
		})
	}
	expiry := cfg.PresignExpiry
	if expiry <= 0 {
		expiry = 15 * time.Minute
	}
	return &S3Client{
		taskRetention: cfg.TaskRetentionEnabled,
		bucket:        cfg.S3Bucket,
		client:        client,
		presign:       s3.NewPresignClient(presignClient),
		expiry:        expiry,
		guard:         guard,
	}, nil
}

// Bucket returns the configured bucket name.
func (s *S3Client) Bucket() string { return s.bucket }

// Expiry returns the default presigned URL TTL.
func (s *S3Client) Expiry() time.Duration { return s.expiry }

// RawClient exposes the underlying AWS S3 client for advanced operations.
func (s *S3Client) RawClient() *s3.Client { return s.client }

// PresignClient exposes the underlying AWS S3 presign client.
func (s *S3Client) PresignClient() *s3.PresignClient { return s.presign }

// CapRetentionTTL rounds remaining lifetime down to whole seconds so a signed
// URL can never outlive the retention deadline.
func CapRetentionTTL(now time.Time, ttl time.Duration, deadline time.Time) (time.Duration, error) {
	remaining := deadline.Sub(now)
	if remaining < time.Second {
		return 0, fmt.Errorf("task expired")
	}
	if ttl > remaining {
		ttl = remaining
	}
	return ttl.Truncate(time.Second), nil
}

func (s *S3Client) capExpiry(ctx context.Context, key string, ttl time.Duration) (time.Duration, error) {
	if !s.taskRetention {
		return ttl, nil
	}
	if s.guard == nil {
		parts := strings.Split(key, "/")
		if len(parts) >= 5 && parts[0] == "organizations" && parts[2] == "workflows" {
			return 0, fmt.Errorf("retention identity unavailable")
		}
		return ttl, nil
	}
	return s.guard.CapPresignTTL(ctx, key, ttl)
}

func (s *S3Client) withWriteGuard(ctx context.Context, key string, write func() error) error {
	if !s.taskRetention {
		return write()
	}
	if s.guard == nil {
		parts := strings.Split(key, "/")
		if len(parts) >= 5 && parts[0] == "organizations" && parts[2] == "workflows" {
			return fmt.Errorf("retention identity unavailable")
		}
		return write()
	}
	return s.guard.WithWriteLock(ctx, key, write)
}

func (s *S3Client) PresignUpload(ctx context.Context, key string) (string, error) {
	expiry, err := s.capExpiry(ctx, key, s.expiry)
	if err != nil {
		return "", err
	}
	req, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), ContentType: aws.String("application/octet-stream"),
	}, func(o *s3.PresignOptions) { o.Expires = expiry })
	if err != nil {
		return "", fmt.Errorf("presign S3 upload: %w", err)
	}
	return req.URL, nil
}

func (s *S3Client) CreateMultipartUnchecked(ctx context.Context, key, contentType string) (string, error) {
	output, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), ContentType: aws.String(contentType),
	})
	if err != nil || output.UploadId == nil || strings.TrimSpace(*output.UploadId) == "" {
		if err != nil {
			return "", fmt.Errorf("create S3 multipart upload: %w", err)
		}
		return "", fmt.Errorf("create S3 multipart upload returned no upload id")
	}
	return *output.UploadId, nil
}

func (s *S3Client) CreateMultipart(ctx context.Context, key, contentType string) (string, error) {
	var uploadID string
	err := s.withWriteGuard(ctx, key, func() error {
		var err error
		uploadID, err = s.CreateMultipartUnchecked(ctx, key, contentType)
		return err
	})
	return uploadID, err
}

func (s *S3Client) PresignUploadPart(ctx context.Context, key, uploadID string, partNumber int) (string, error) {
	expiry, err := s.capExpiry(ctx, key, s.expiry)
	if err != nil {
		return "", err
	}
	req, err := s.presign.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), UploadId: aws.String(uploadID), PartNumber: aws.Int32(int32(partNumber)),
	}, func(o *s3.PresignOptions) { o.Expires = expiry })
	if err != nil {
		return "", fmt.Errorf("presign S3 upload part: %w", err)
	}
	return req.URL, nil
}

func (s *S3Client) CompleteMultipartUnchecked(ctx context.Context, key, uploadID string, parts []MultipartPart) error {
	completed := make([]s3types.CompletedPart, 0, len(parts))
	for _, part := range parts {
		etag := part.ETag
		number := int32(part.Number)
		completed = append(completed, s3types.CompletedPart{ETag: aws.String(etag), PartNumber: &number})
	}
	_, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &s3types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return fmt.Errorf("complete S3 multipart upload: %w", err)
	}
	return nil
}

func (s *S3Client) CompleteMultipart(ctx context.Context, key, uploadID string, parts []MultipartPart) error {
	return s.withWriteGuard(ctx, key, func() error {
		return s.CompleteMultipartUnchecked(ctx, key, uploadID, parts)
	})
}

func (s *S3Client) AbortMultipart(ctx context.Context, key, uploadID string) error {
	_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), UploadId: aws.String(uploadID),
	})
	if err != nil {
		return fmt.Errorf("abort S3 multipart upload: %w", err)
	}
	return nil
}

func (s *S3Client) PutUnchecked(ctx context.Context, key, contentType string, body []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(body),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return fmt.Errorf("put S3 object %s: %w", key, err)
	}
	return nil
}

func (s *S3Client) Put(ctx context.Context, key, contentType string, body []byte) error {
	return s.withWriteGuard(ctx, key, func() error {
		return s.PutUnchecked(ctx, key, contentType, body)
	})
}

func (s *S3Client) PutReaderUnchecked(ctx context.Context, key, contentType string, body io.Reader, size int64) error {
	input := &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		Body:        body,
		ContentType: aws.String(contentType),
	}
	if size >= 0 {
		input.ContentLength = aws.Int64(size)
	}
	if _, err := s.client.PutObject(ctx, input); err != nil {
		return fmt.Errorf("put S3 object %s: %w", key, err)
	}
	return nil
}

func (s *S3Client) PutReader(ctx context.Context, key, contentType string, body io.Reader, size int64) error {
	return s.withWriteGuard(ctx, key, func() error {
		return s.PutReaderUnchecked(ctx, key, contentType, body, size)
	})
}

func (s *S3Client) PresignDownload(ctx context.Context, key, filename string) (string, error) {
	return s.PresignDownloadWithExpiry(ctx, key, filename, s.expiry)
}

func (s *S3Client) PresignDownloadWithExpiry(ctx context.Context, key, filename string, expiry time.Duration) (string, error) {
	if expiry <= 0 {
		expiry = s.expiry
	}
	expiry, err := s.capExpiry(ctx, key, expiry)
	if err != nil {
		return "", err
	}
	disposition := fmt.Sprintf("attachment; filename=%q", filename)
	req, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key), ResponseContentDisposition: aws.String(disposition),
	}, func(o *s3.PresignOptions) { o.Expires = expiry })
	if err != nil {
		return "", fmt.Errorf("presign S3 download: %w", err)
	}
	return req.URL, nil
}

func (s *S3Client) PresignRead(ctx context.Context, key string, expiry time.Duration) (string, error) {
	if expiry <= 0 {
		expiry = s.expiry
	}
	expiry, err := s.capExpiry(ctx, key, expiry)
	if err != nil {
		return "", err
	}
	req, err := s.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key),
	}, func(o *s3.PresignOptions) { o.Expires = expiry })
	if err != nil {
		return "", fmt.Errorf("presign S3 read: %w", err)
	}
	return req.URL, nil
}

func (s *S3Client) Stat(ctx context.Context, key string) (int64, error) {
	output, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key),
	})
	if err != nil {
		return 0, fmt.Errorf("stat S3 object: %w", err)
	}
	return aws.ToInt64(output.ContentLength), nil
}

func (s *S3Client) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("delete S3 object: %w", err)
	}
	return nil
}

func (s *S3Client) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	output, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket), Key: aws.String(key),
	})
	if err != nil {
		return nil, err
	}
	return output.Body, nil
}

func (s *S3Client) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	var items []ObjectInfo
	var token *string
	for {
		output, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket: aws.String(s.bucket), Prefix: aws.String(prefix), ContinuationToken: token,
		})
		if err != nil {
			return nil, fmt.Errorf("list S3 objects: %w", err)
		}
		for _, object := range output.Contents {
			if object.Key == nil || strings.HasSuffix(*object.Key, "/") {
				continue
			}
			item := ObjectInfo{Key: *object.Key, Size: aws.ToInt64(object.Size)}
			if object.LastModified != nil {
				item.LastModified = *object.LastModified
			}
			items = append(items, item)
		}
		if !aws.ToBool(output.IsTruncated) || output.NextContinuationToken == nil {
			break
		}
		token = output.NextContinuationToken
	}
	return items, nil
}
