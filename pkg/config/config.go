// Package config provides shared environment loading and startup validation
// primitives for SchemaBio backends built on the Octopus framework.
package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config holds the domain-agnostic base runtime configuration shared across
// SchemaBio products (e.g. YiJian germline, ZhiJi somatic).
type Config struct {
	Product                       string // e.g. "germline" or "somatic"
	ExampleDataEnabled            bool
	ExampleDataCleanupEnabled     bool
	Edition                       string
	RetentionCleanupEnabled       bool
	RetentionBackupPolicyVerified bool
	Server                        ServerConfig
	Database                      DatabaseConfig
	Task                          TaskConfig
	Sepiida                       SepiidaConfig
	Parquet                       ParquetConfig
	ResultQuery                   ResultQueryConfig
	JWT                           JWTConfig
	ExternalAuth                  ExternalAuthConfig
	Overlay                       OverlayConfig
	LLM                           LLMConfig
	AI                            AIConfig
	Storage                       StorageConfig
	Report                        ReportConfig
	IGV                           IGVConfig
}

type ServerConfig struct {
	Port           string
	Mode           string
	AllowedOrigins string   // comma-separated CORS allowed origins
	TrustedProxies []string // explicit IP/CIDR list allowed to supply forwarded client IPs
	WebUpstreamURL string   // optional internal web frontend URL (e.g. http://127.0.0.1:3001) for single-port unified serving
}

type DatabaseConfig struct {
	Driver string
	DSN    string
}

type TaskConfig struct {
	ReferenceDir     string
	OutputDir        string
	TemplateDir      string
	ArchiveDir       string
	ArchiveCleanup   bool
	MaxConcurrent    int
	DefaultExecutor  string // local, slurm, lsf, cvm_spot
	MiniWDLPath      string
	MiniWDLSlurmPath string
	MiniWDLLSFPath   string
}

type SepiidaConfig struct {
	ServerURL          string
	QueryKey           string
	Enabled            bool
	FirstReportTimeout time.Duration
	QueryGracePeriod   time.Duration
}

type ParquetConfig struct {
	Enabled      bool
	OutputDir    string
	FilePatterns []string
}

type ResultQueryConfig struct {
	TempDir       string
	ReferenceDir  string
	CacheDir      string
	AssessmentDir string
}

type JWTConfig struct {
	Secret                    string
	Issuer                    string
	ExpireDuration            time.Duration
	RefreshDuration           time.Duration
	CookieDomain              string
	CookieSecure              bool
	ClientPasswordHashEnabled bool
}

type ExternalAuthConfig struct {
	Enabled        bool
	SharedSecret   string
	CallbackSecret string
	HeaderName     string
	UserIDHeader   string
	EmailHeader    string
	RoleHeader     string
	OrgIDHeader    string
}

type OverlayConfig struct {
	Enabled           bool
	BaseURL           string
	SharedSecret      string
	Product           string
	Timeout           time.Duration
	DispatchTimeout   time.Duration
	FailOpen          bool
	TaskAdmissionPath string
	TaskEventPath     string
	TaskDispatchPath  string
	TaskCancelPath    string
}

type LLMConfig struct {
	BaseURL           string
	APIKey            string
	Model             string
	Enabled           bool
	AllowedModels     []string
	ProxyMaxBodyBytes int64
}

// AIConfig configures the embedded Octopus AI Native Runtime (migrated from SepiLens).
type AIConfig struct {
	Enabled               bool
	AIOnly                bool
	AllowPrivateEndpoints bool
	AllowUnapprovedAI     bool
	RequireRuleApproval   bool
	AllowFakeIPRetrieval  bool
	Simulation            bool
	RetentionDays         int
	Workers               int
	MaxEvidenceBytes      int64
	MasterKey             string
	StoreDriver           string // "postgres" (default) | "sqlite"
	SQLitePath            string
	ApprovalPublicKey     string
	SourcePoliciesJSON    string
}

type StorageConfig struct {
	DownloadProtectionEnabled     bool
	DownloadCLSRegion             string
	DownloadCLSTopicID            string
	DownloadCLSCredentialsFile    string
	TaskRetentionEnabled          bool
	ResultDownloadLinkTTL         time.Duration
	ResultDownloadRefreshInterval time.Duration
	ResultDownloadMaxIssues       int
	ResultDownloadTrafficLimit    int64
	ResultDownloadPauseFile       string
	BAMRetentionDays              int
	BAMCleanupEnabled             bool
	Provider                      string // local or s3
	LocalDir                      string
	MaxSizeMB                     int
	RetentionDays                 int
	PresignExpiry                 time.Duration
	CVMInputPresignExpiry         time.Duration
	S3Endpoint                    string
	S3PublicEndpoint              string
	S3Region                      string
	S3Bucket                      string
	CVMReferenceBucket            string
	CVMReferenceAccessKey         string
	CVMReferenceSecretKey         string
	S3AccessKey                   string
	S3SecretKey                   string
	S3SessionToken                string
	S3UsePathStyle                bool
	ScanLocalDir                  string
	S3ScanPrefix                  string
	ScanOrgID                     string
	ScanUserID                    int
	ScanInterval                  time.Duration
}

type ReportConfig struct {
	PackageMaxSizeMB int
	RequestTimeout   time.Duration
}

type IGVConfig struct {
	ReferenceProxyBaseURL string
	HG19                  IGVReferenceConfig
	HG38                  IGVReferenceConfig
	TrackURLExpiry        time.Duration
}

type IGVReferenceConfig struct {
	FASTAPath         string
	FASTAURL          string
	FAIURL            string
	AliasURL          string
	CytobandURL       string
	GeneTrackURL      string
	GeneTrackIndexURL string
}

// Defaults allows a product application (e.g. YiJian or ZhiJi) to specify
// product-specific defaults before reading environment overrides.
type Defaults struct {
	Product     string
	DefaultDSN  string
	TemplateDir string
	JWTIssuer   string
}

// Load loads configuration from environment variables and mounted secret files.
func Load(opts ...Defaults) *Config {
	def := Defaults{
		Product:     "",
		DefaultDSN:  "host=localhost user=octopus password=octopus dbname=octopus port=5432 sslmode=disable TimeZone=Asia/Shanghai",
		TemplateDir: "/data/templates",
		JWTIssuer:   "octopus",
	}
	if len(opts) > 0 {
		if opts[0].Product != "" {
			def.Product = opts[0].Product
		}
		if opts[0].DefaultDSN != "" {
			def.DefaultDSN = opts[0].DefaultDSN
		}
		if opts[0].TemplateDir != "" {
			def.TemplateDir = opts[0].TemplateDir
		}
		if opts[0].JWTIssuer != "" {
			def.JWTIssuer = opts[0].JWTIssuer
		}
	}

	product := strings.ToLower(strings.TrimSpace(GetEnv("SCHEMABIO_PRODUCT", def.Product)))
	storageProvider := strings.ToLower(strings.TrimSpace(GetEnv("STORAGE_PROVIDER", "local")))
	cosRegion := FirstNonEmptyEnv("COS_REGION", "TENCENT_REGION")
	cosBucket := strings.TrimSpace(GetEnv("COS_BUCKET", ""))
	s3Endpoint := strings.TrimSpace(GetEnv("S3_ENDPOINT", ""))
	s3PublicEndpoint := strings.TrimSpace(GetEnv("S3_PUBLIC_ENDPOINT", ""))
	s3Region := GetEnv("S3_REGION", "us-east-1")
	s3Bucket := strings.TrimSpace(GetEnv("S3_BUCKET", ""))
	s3AccessKey, s3SecretKey := FirstCredentialPair([2]string{"S3_ACCESS_KEY", "S3_SECRET_KEY"})
	parquetCacheDir := strings.TrimSpace(GetEnv("PARQUET_CACHE_DIR", "/data/parquet-cache"))

	if storageProvider == "cos" {
		if cosRegion == "" {
			cosRegion = "ap-guangzhou"
		}
		serviceEndpoint := "https://cos." + cosRegion + ".myqcloud.com"
		if s3Endpoint == "" {
			s3Endpoint = serviceEndpoint
		}
		if s3PublicEndpoint == "" {
			s3PublicEndpoint = serviceEndpoint
		}
		s3Region = cosRegion
		if s3Bucket == "" {
			s3Bucket = cosBucket
		}
		if s3AccessKey == "" && s3SecretKey == "" {
			s3AccessKey, s3SecretKey = FirstCredentialPair(
				[2]string{"COS_SECRET_ID", "COS_SECRET_KEY"},
				[2]string{"TENCENT_SECRET_ID", "TENCENT_SECRET_KEY"},
			)
		}
	}

	return &Config{
		Product:                       product,
		ExampleDataEnabled:            GetEnv("EXAMPLE_DATA_ENABLED", "false") == "true",
		ExampleDataCleanupEnabled:     GetEnv("EXAMPLE_DATA_CLEANUP_ENABLED", "false") == "true",
		Edition:                       GetEnv("DEPLOYMENT_EDITION", "opensource"),
		RetentionCleanupEnabled:       GetEnv("RETENTION_CLEANUP_ENABLED", "false") == "true",
		RetentionBackupPolicyVerified: GetEnv("RETENTION_BACKUP_POLICY_VERIFIED", "false") == "true",
		Server: ServerConfig{
			Port:           GetEnv("SERVER_PORT", "8080"),
			Mode:           GetEnv("GIN_MODE", "debug"),
			AllowedOrigins: GetEnv("CORS_ALLOWED_ORIGINS", "http://localhost:3000,http://localhost:3001,http://localhost:3002"),
			TrustedProxies: SplitComma(GetEnv("TRUSTED_PROXIES", "")),
			WebUpstreamURL: strings.TrimSpace(GetEnv("WEB_UPSTREAM_URL", "")),
		},
		Database: DatabaseConfig{
			Driver: GetEnv("DB_DRIVER", "postgres"),
			DSN:    GetEnv("DB_DSN", def.DefaultDSN),
		},
		Task: TaskConfig{
			ReferenceDir:     GetEnv("WORKFLOW_REFERENCE_DIR", ""),
			OutputDir:        GetEnv("OUTPUT_DIR", "/mnt/data/output"),
			TemplateDir:      GetEnv("TEMPLATE_DIR", def.TemplateDir),
			ArchiveDir:       GetEnv("ARCHIVE_DIR", "/mnt/data/archive"),
			ArchiveCleanup:   GetEnv("ARCHIVE_CLEANUP", "false") == "true",
			MaxConcurrent:    10,
			DefaultExecutor:  GetEnv("DEFAULT_EXECUTOR", "local"),
			MiniWDLPath:      GetEnv("MINIWDL_PATH", "miniwdl"),
			MiniWDLSlurmPath: GetEnv("MINIWDL_SLURM_PATH", "miniwdl-slurm"),
			MiniWDLLSFPath:   GetEnv("MINIWDL_LSF_PATH", "miniwdl-lsf"),
		},
		Sepiida: SepiidaConfig{
			ServerURL:          GetEnv("SEPIIDA_URL", "http://localhost:9090"),
			QueryKey:           GetEnvOrFile("SEPIIDA_QUERY_KEY", ""),
			Enabled:            GetEnv("SEPIIDA_ENABLED", "true") == "true",
			FirstReportTimeout: ParseDuration(GetEnv("SEPIIDA_FIRST_REPORT_TIMEOUT", "10m")),
			QueryGracePeriod:   ParseDuration(GetEnv("SEPIIDA_QUERY_GRACE_PERIOD", "30m")),
		},
		Parquet: ParquetConfig{
			Enabled:      GetEnv("PARQUET_ENABLED", "true") == "true",
			OutputDir:    GetEnv("PARQUET_DIR", ""),
			FilePatterns: []string{"*.csv", "*.tsv", "*.txt"},
		},
		ResultQuery: ResultQueryConfig{
			TempDir:       strings.TrimSpace(GetEnv("RESULT_ENGINE_TEMP_DIR", filepath.Join(parquetCacheDir, "tmp"))),
			ReferenceDir:  strings.TrimSpace(GetEnv("ASSESSMENT_REFERENCE_DIR", filepath.Join(parquetCacheDir, "reference"))),
			CacheDir:      parquetCacheDir,
			AssessmentDir: strings.TrimSpace(GetEnv("PARQUET_ASSESSMENT_DIR", filepath.Join(parquetCacheDir, "assessments"))),
		},
		JWT: JWTConfig{
			Secret:                    GetEnvOrFile("JWT_SECRET", "octopus-secret-key-change-in-production"),
			Issuer:                    GetEnv("JWT_ISSUER", def.JWTIssuer),
			ExpireDuration:            ParseDuration(GetEnv("JWT_EXPIRE", "24h")),
			RefreshDuration:           ParseDuration(GetEnv("JWT_REFRESH", "168h")),
			CookieDomain:              GetEnv("JWT_COOKIE_DOMAIN", ""),
			CookieSecure:              GetEnv("JWT_COOKIE_SECURE", "false") == "true",
			ClientPasswordHashEnabled: GetEnv("CLIENT_PASSWORD_HASH_ENABLED", "false") == "true",
		},
		ExternalAuth: ExternalAuthConfig{
			Enabled:        GetEnv("EXTERNAL_AUTH_ENABLED", "false") == "true",
			SharedSecret:   GetEnvOrFile("EXTERNAL_AUTH_SHARED_SECRET", ""),
			CallbackSecret: GetEnvOrFile("CVM_CALLBACK_SECRET", ""),
			HeaderName:     GetEnv("EXTERNAL_AUTH_HEADER", "X-Octopus-External-Auth"),
			UserIDHeader:   GetEnv("EXTERNAL_AUTH_USER_ID_HEADER", "X-Octopus-User-ID"),
			EmailHeader:    GetEnv("EXTERNAL_AUTH_EMAIL_HEADER", "X-Octopus-User-Email"),
			RoleHeader:     GetEnv("EXTERNAL_AUTH_ROLE_HEADER", "X-Octopus-User-Role"),
			OrgIDHeader:    GetEnv("EXTERNAL_AUTH_ORG_ID_HEADER", "X-Octopus-Org-ID"),
		},
		Overlay: OverlayConfig{
			Enabled:           GetEnv("OVERLAY_ENABLED", "false") == "true",
			BaseURL:           GetEnv("OVERLAY_BASE_URL", ""),
			SharedSecret:      GetEnvOrFile("OVERLAY_SHARED_SECRET", ""),
			Product:           strings.ToLower(strings.TrimSpace(GetEnv("OVERLAY_PRODUCT", product))),
			Timeout:           ParseDuration(GetEnv("OVERLAY_TIMEOUT", "5s")),
			DispatchTimeout:   ParseDuration(GetEnv("OVERLAY_DISPATCH_TIMEOUT", "30s")),
			FailOpen:          GetEnv("OVERLAY_FAIL_OPEN", "false") == "true",
			TaskAdmissionPath: GetEnv("OVERLAY_TASK_ADMISSION_PATH", "/api/v1/overlay/tasks/admit"),
			TaskEventPath:     GetEnv("OVERLAY_TASK_EVENT_PATH", "/api/v1/overlay/tasks/events"),
			TaskDispatchPath:  GetEnv("OVERLAY_TASK_DISPATCH_PATH", "/api/v1/overlay/tasks/dispatch"),
			TaskCancelPath:    GetEnv("OVERLAY_TASK_CANCEL_PATH", "/api/v1/overlay/tasks/cancel"),
		},
		LLM: LLMConfig{
			BaseURL:           GetEnv("LLM_BASE_URL", ""),
			APIKey:            GetEnv("LLM_API_KEY", ""),
			Model:             GetEnv("LLM_MODEL", "gpt-4o"),
			Enabled:           GetEnv("LLM_ENABLED", "false") == "true",
			AllowedModels:     loadAllowedModels(GetEnv("LLM_MODEL", "gpt-4o")),
			ProxyMaxBodyBytes: int64(ParseIntEnv("LLM_PROXY_MAX_BODY_MB", 2)) << 20,
		},
		AI: loadAIConfig(),
		Storage: StorageConfig{
			DownloadProtectionEnabled:     GetEnv("DOWNLOAD_PROTECTION_ENABLED", "false") == "true",
			DownloadCLSRegion:             GetEnv("DOWNLOAD_CLS_REGION", ""),
			DownloadCLSTopicID:            GetEnv("DOWNLOAD_CLS_TOPIC_ID", ""),
			DownloadCLSCredentialsFile:    GetEnv("DOWNLOAD_CLS_CREDENTIALS_FILE", ""),
			TaskRetentionEnabled:          GetEnv("DEPLOYMENT_EDITION", "opensource") == "saas",
			ResultDownloadLinkTTL:         ParseDuration(GetEnv("RESULT_DOWNLOAD_LINK_TTL", "30m")),
			ResultDownloadRefreshInterval: ParseDuration(GetEnv("RESULT_DOWNLOAD_REFRESH_INTERVAL", "60s")),
			ResultDownloadMaxIssues:       ParseIntEnv("RESULT_DOWNLOAD_MAX_ISSUES", 12),
			ResultDownloadTrafficLimit:    int64(ParseIntEnv("RESULT_DOWNLOAD_TRAFFIC_LIMIT_BPS", 83886080)),
			ResultDownloadPauseFile:       GetEnv("RESULT_DOWNLOAD_PAUSE_FILE", "/data/archive/.downloads-paused"),
			Provider:                      normalizeStorageProvider(storageProvider),
			LocalDir:                      GetEnv("STORAGE_LOCAL_DIR", "/mnt/data/uploads"),
			MaxSizeMB:                     ParseIntEnv("UPLOAD_MAX_SIZE_MB", 20480),
			RetentionDays:                 ParseIntEnv("DATA_RETENTION_DAYS", 0),
			BAMRetentionDays:              ParseIntEnv("BAM_RETENTION_DAYS", 0),
			BAMCleanupEnabled:             GetEnv("BAM_CLEANUP_ENABLED", "false") == "true",
			PresignExpiry:                 ParseDuration(GetEnv("STORAGE_PRESIGN_EXPIRE", "15m")),
			CVMInputPresignExpiry:         ParseDuration(GetEnv("CVM_INPUT_PRESIGN_EXPIRE", "1h")),
			S3Endpoint:                    s3Endpoint,
			S3PublicEndpoint:              s3PublicEndpoint,
			S3Region:                      s3Region,
			S3Bucket:                      s3Bucket,
			CVMReferenceBucket:            strings.TrimSpace(GetEnv("CVM_REFERENCE_BUCKET", "schemabio-1327430028")),
			CVMReferenceAccessKey:         strings.TrimSpace(GetEnvOrFile("CVM_REFERENCE_SECRET_ID", "")),
			CVMReferenceSecretKey:         strings.TrimSpace(GetEnvOrFile("CVM_REFERENCE_SECRET_KEY", "")),
			S3AccessKey:                   s3AccessKey,
			S3SecretKey:                   s3SecretKey,
			S3SessionToken:                GetEnvOrFile("S3_SESSION_TOKEN", ""),
			S3UsePathStyle:                GetEnv("S3_USE_PATH_STYLE", "false") == "true",
			ScanLocalDir:                  strings.TrimSpace(GetEnv("DATA_SCAN_LOCAL_DIR", "")),
			S3ScanPrefix:                  strings.Trim(strings.TrimSpace(GetEnv("S3_SCAN_PREFIX", "")), "/"),
			ScanOrgID:                     strings.TrimSpace(GetEnv("DATA_SCAN_ORG_ID", "")),
			ScanUserID:                    ParseIntEnv("DATA_SCAN_USER_ID", 1),
			ScanInterval:                  ParseDuration(GetEnv("DATA_SCAN_INTERVAL", "1m")),
		},
		Report: ReportConfig{
			PackageMaxSizeMB: ParseIntEnv("REPORT_PACKAGE_MAX_SIZE_MB", 20*1024),
			RequestTimeout:   ParseDuration(GetEnv("REPORT_REQUEST_TIMEOUT", "5m")),
		},
		IGV: IGVConfig{
			ReferenceProxyBaseURL: strings.TrimRight(strings.TrimSpace(GetEnv("IGV_REFERENCE_PROXY_BASE_URL", "")), "/"),
			HG19: IGVReferenceConfig{
				FASTAPath:         strings.TrimSpace(GetEnv("IGV_HG19_FASTA_PATH", "")),
				FASTAURL:          strings.TrimSpace(GetEnv("IGV_HG19_FASTA_URL", "")),
				FAIURL:            strings.TrimSpace(GetEnv("IGV_HG19_FAI_URL", "")),
				AliasURL:          strings.TrimSpace(GetEnv("IGV_HG19_ALIAS_URL", "")),
				CytobandURL:       strings.TrimSpace(GetEnv("IGV_HG19_CYTOBAND_URL", "")),
				GeneTrackURL:      strings.TrimSpace(GetEnv("IGV_HG19_GENE_TRACK_URL", "")),
				GeneTrackIndexURL: strings.TrimSpace(GetEnv("IGV_HG19_GENE_TRACK_INDEX_URL", "")),
			},
			HG38: IGVReferenceConfig{
				FASTAPath:         strings.TrimSpace(GetEnv("IGV_HG38_FASTA_PATH", "")),
				FASTAURL:          strings.TrimSpace(GetEnv("IGV_HG38_FASTA_URL", "")),
				FAIURL:            strings.TrimSpace(GetEnv("IGV_HG38_FAI_URL", "")),
				AliasURL:          strings.TrimSpace(GetEnv("IGV_HG38_ALIAS_URL", "")),
				CytobandURL:       strings.TrimSpace(GetEnv("IGV_HG38_CYTOBAND_URL", "")),
				GeneTrackURL:      strings.TrimSpace(GetEnv("IGV_HG38_GENE_TRACK_URL", "")),
				GeneTrackIndexURL: strings.TrimSpace(GetEnv("IGV_HG38_GENE_TRACK_INDEX_URL", "")),
			},
			TrackURLExpiry: ParseDuration(GetEnv("IGV_TRACK_URL_EXPIRE", "10m")),
		},
	}
}

func (c *Config) IsSaaS() bool { return c != nil && c.Edition == "saas" }

// GetEnv returns the environment variable value or defaultValue when unset/empty.
func GetEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// ParseDuration parses a Go duration string or integer hour count.
func ParseDuration(s string) time.Duration {
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}
	if hours, err := strconv.Atoi(s); err == nil {
		return time.Duration(hours) * time.Hour
	}
	return 24 * time.Hour
}

// ParseIntEnv parses an integer environment variable with fallback.
func ParseIntEnv(key string, defaultValue int) int {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	n, err := strconv.Atoi(val)
	if err != nil {
		return defaultValue
	}
	return n
}

// GetEnvFloat parses a float64 environment variable with fallback.
func GetEnvFloat(key string, defaultValue float64) float64 {
	val := os.Getenv(key)
	if val == "" {
		return defaultValue
	}
	f, err := strconv.ParseFloat(val, 64)
	if err != nil {
		return defaultValue
	}
	return f
}

// GetEnvOrFile reads a secret from envKey first, falling back to envKey+"_FILE".
func GetEnvOrFile(envKey, defaultValue string) string {
	if value := os.Getenv(envKey); value != "" {
		return value
	}
	filePath := os.Getenv(envKey + "_FILE")
	if filePath != "" {
		data, err := os.ReadFile(filePath)
		if err == nil {
			lines := strings.Split(string(data), "\n")
			var result []string
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if line != "" && !strings.HasPrefix(line, "#") {
					result = append(result, line)
				}
			}
			if len(result) > 0 {
				return strings.Join(result, "\n")
			}
		}
	}
	return defaultValue
}

// FirstNonEmptyEnv returns the first non-empty trimmed environment variable.
func FirstNonEmptyEnv(names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}

// FirstCredentialPair returns the first populated (id, key) env/file pair.
func FirstCredentialPair(pairs ...[2]string) (string, string) {
	for _, pair := range pairs {
		id := strings.TrimSpace(GetEnvOrFile(pair[0], ""))
		key := strings.TrimSpace(GetEnvOrFile(pair[1], ""))
		if id != "" || key != "" {
			return id, key
		}
	}
	return "", ""
}

// SplitComma splits a comma-separated string, trimming whitespace and omitting blanks.
func SplitComma(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func normalizeStorageProvider(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return "local"
	}
	if provider == "cos" {
		return "s3"
	}
	if provider != "local" && provider != "s3" {
		return "local"
	}
	return provider
}

func LoadAllowedModels(model string) []string {
	env := os.Getenv("LLM_ALLOWED_MODELS")
	if env == "" {
		return []string{model}
	}
	return SplitComma(env)
}

func loadAllowedModels(model string) []string { return LoadAllowedModels(model) }

func loadAIConfig() AIConfig {
	aiMode := strings.ToLower(strings.TrimSpace(FirstNonEmptyEnv("AI_MODE", "SEPILENS_AI_MODE")))
	enabled := GetEnv("AI_ENABLED", "") == "true" || aiMode == "enabled"
	requireApproval := true
	if raw := strings.ToLower(strings.TrimSpace(FirstNonEmptyEnv("AI_REQUIRE_RULE_APPROVAL", "SEPILENS_REQUIRE_RULE_APPROVAL"))); raw == "false" {
		requireApproval = false
	}
	masterKey := strings.TrimSpace(GetEnvOrFile("AI_MASTER_KEY", ""))
	if masterKey == "" {
		masterKey = strings.TrimSpace(GetEnvOrFile("AI_ASSISTANCE_MASTER_KEY", ""))
	}
	if masterKey == "" {
		masterKey = strings.TrimSpace(GetEnvOrFile("SEPILENS_MASTER_KEY", ""))
	}
	driver := strings.ToLower(strings.TrimSpace(GetEnv("AI_STORE_DRIVER", "postgres")))
	if driver == "" {
		driver = "postgres"
	}
	maxBytes := int64(8 << 20)
	if raw := strings.TrimSpace(FirstNonEmptyEnv("AI_MAX_EVIDENCE_BYTES", "SEPILENS_MAX_EVIDENCE_BYTES")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed >= 1024 && parsed <= 64<<20 {
			maxBytes = parsed
		}
	}
	retentionDays := ParseIntEnv("AI_RETENTION_DAYS", ParseIntEnv("SEPILENS_RETENTION_DAYS", 90))
	if retentionDays < 1 {
		retentionDays = 90
	}
	workers := ParseIntEnv("AI_WORKERS", 2)
	if workers < 1 {
		workers = 2
	}
	return AIConfig{
		Enabled:               enabled,
		AIOnly:                strings.EqualFold(FirstNonEmptyEnv("AI_ONLY", "SEPILENS_AI_ONLY"), "true"),
		AllowPrivateEndpoints: strings.EqualFold(FirstNonEmptyEnv("AI_ALLOW_PRIVATE_ENDPOINTS", "AI_ASSISTANCE_ALLOW_PRIVATE_ENDPOINTS", "SEPILENS_ALLOW_PRIVATE_ENDPOINTS"), "true"),
		AllowUnapprovedAI:     !requireApproval,
		RequireRuleApproval:   requireApproval,
		AllowFakeIPRetrieval:  strings.EqualFold(FirstNonEmptyEnv("AI_RETRIEVAL_ALLOW_FAKE_IP", "SEPILENS_RETRIEVAL_ALLOW_FAKE_IP"), "true"),
		Simulation:            strings.EqualFold(FirstNonEmptyEnv("AI_SIMULATION", "SEPILENS_SIMULATION"), "true"),
		RetentionDays:         retentionDays,
		Workers:               workers,
		MaxEvidenceBytes:      maxBytes,
		MasterKey:             masterKey,
		StoreDriver:           driver,
		SQLitePath:            strings.TrimSpace(FirstNonEmptyEnv("AI_SQLITE_PATH", "SEPILENS_DB_PATH")),
		ApprovalPublicKey:     strings.TrimSpace(FirstNonEmptyEnv("AI_APPROVAL_PUBLIC_KEY", "SEPILENS_APPROVAL_PUBLIC_KEY")),
		SourcePoliciesJSON:    strings.TrimSpace(FirstNonEmptyEnv("AI_SOURCE_POLICIES", "SEPILENS_SOURCE_POLICIES")),
	}
}
