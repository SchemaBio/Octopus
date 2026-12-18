package resultengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"github.com/SchemaBio/Octopus/pkg/pathsafe"
)

type sourceIdentity struct {
	hash string
	info os.FileInfo
}

func (e *Engine) verifySource(ctx context.Context, q Request) (string, error) {
	path, err := pathsafe.ResolveExistingWithin(e.Root, q.FilePath)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("parquet source is not a regular file")
	}
	cached, ok := e.identities.Load(path)
	identity, valid := cached.(sourceIdentity)
	if !ok || !valid || !os.SameFile(info, identity.info) || info.Size() != identity.info.Size() || info.ModTime() != identity.info.ModTime() {
		hash := sha256.New()
		buffer := make([]byte, 65536)
		for {
			if err = ctx.Err(); err != nil {
				return "", err
			}
			n, readErr := file.Read(buffer)
			if n > 0 {
				hash.Write(buffer[:n])
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return "", readErr
			}
		}
		after, err := file.Stat()
		if err != nil {
			return "", err
		}
		if after.Size() != info.Size() || after.ModTime() != info.ModTime() {
			return "", fmt.Errorf("parquet source changed while hashing")
		}
		identity = sourceIdentity{hash: hex.EncodeToString(hash.Sum(nil)), info: info}
		e.identities.Store(path, identity)
	}
	if identity.hash != q.ObjectHash {
		return "", fmt.Errorf("parquet fingerprint mismatch")
	}
	if err := e.profile.ValidateRowRemap(q.SampleColumnRoles); err != nil {
		return "", err
	}
	return path, nil
}

func (e *Engine) openSource(ctx context.Context, q Request, projectedCols ...string) (*Reader, error) {
	path, err := e.verifySource(ctx, q)
	if err != nil {
		return nil, err
	}
	return e.openVerifiedPath(ctx, path, q.SampleColumnRoles, projectedCols...)
}

func (e *Engine) openVerifiedPath(ctx context.Context, path string, roles map[string]string, projectedCols ...string) (*Reader, error) {
	opts := []OpenOption{}
	if len(projectedCols) > 0 {
		opts = append(opts, WithProjectedColumns(projectedCols))
	}
	if len(roles) > 0 {
		opts = append(opts, WithRowRemapper(func(row map[string]interface{}) {
			e.profile.RemapRow(row, roles)
		}))
	}
	return Open(ctx, e.Root, path, opts...)
}
