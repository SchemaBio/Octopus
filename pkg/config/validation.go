package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

// RequireSecureRuntime refuses non-release Gin modes unless the operator
// explicitly opts into insecure development.
func RequireSecureRuntime(mode string) error {
	if mode == "release" {
		return nil
	}
	if os.Getenv("ALLOW_INSECURE_DEV") == "true" {
		return nil
	}
	return fmt.Errorf("GIN_MODE must be release unless ALLOW_INSECURE_DEV=true")
}

// AllowSeed refuses the seed command in release mode unless ALLOW_SEED=true.
func AllowSeed(mode string) error {
	if mode != "release" {
		return nil
	}
	if os.Getenv("ALLOW_SEED") == "true" {
		return nil
	}
	return fmt.Errorf("cmd/seed is disabled in release mode unless ALLOW_SEED=true")
}

// ValidateStartup checks the base configuration for security and consistency errors.
func ValidateStartup(cfg *Config) error {
	if (cfg.ExampleDataEnabled || cfg.ExampleDataCleanupEnabled) && !cfg.IsSaaS() {
		return fmt.Errorf("example data requires SaaS edition")
	}
	if cfg.Edition != "" && cfg.Edition != "opensource" && cfg.Edition != "saas" {
		return fmt.Errorf("DEPLOYMENT_EDITION must be opensource or saas")
	}
	if cfg.RetentionCleanupEnabled && !cfg.RetentionBackupPolicyVerified {
		return fmt.Errorf("verify backup and object version policies before enabling retention cleanup")
	}
	if cfg.RetentionCleanupEnabled && !cfg.IsSaaS() {
		return fmt.Errorf("retention cleanup requires SaaS edition")
	}
	if cfg.IsSaaS() && (!cfg.Overlay.Enabled || cfg.Storage.Provider != "s3") {
		return fmt.Errorf("SaaS requires the overlay and object storage")
	}
	if cfg.Storage.DownloadProtectionEnabled && (!cfg.IsSaaS() || cfg.Storage.DownloadCLSRegion == "" || cfg.Storage.DownloadCLSTopicID == "" || cfg.Storage.DownloadCLSCredentialsFile == "") {
		return fmt.Errorf("download protection requires SaaS and DOWNLOAD_CLS_REGION, DOWNLOAD_CLS_TOPIC_ID, DOWNLOAD_CLS_CREDENTIALS_FILE; verify real log delivery before enabling")
	}

	for _, name := range []string{"PARQUET_QUERY_URL", "RESULT_ENGINE_BACKEND", "SVC_ENGINE_BACKEND"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return fmt.Errorf("%s was removed: result and SVC engines now run in-process; remove this legacy environment setting", name)
		}
	}
	if cfg.Storage.ResultDownloadLinkTTL != 0 && (cfg.Storage.ResultDownloadLinkTTL < time.Minute || cfg.Storage.ResultDownloadLinkTTL > time.Hour) {
		return fmt.Errorf("RESULT_DOWNLOAD_LINK_TTL must be between 1m and 1h")
	}
	ttl := cfg.Storage.ResultDownloadLinkTTL
	if ttl == 0 {
		ttl = 30 * time.Minute
	}
	if cfg.Storage.ResultDownloadRefreshInterval != 0 && (cfg.Storage.ResultDownloadRefreshInterval < time.Second || cfg.Storage.ResultDownloadRefreshInterval > ttl) {
		return fmt.Errorf("RESULT_DOWNLOAD_REFRESH_INTERVAL must be positive and no longer than the link TTL")
	}
	if cfg.Storage.ResultDownloadMaxIssues != 0 && (cfg.Storage.ResultDownloadMaxIssues < 1 || cfg.Storage.ResultDownloadMaxIssues > 100) {
		return fmt.Errorf("RESULT_DOWNLOAD_MAX_ISSUES must be between 1 and 100")
	}
	if cfg.Storage.ResultDownloadTrafficLimit != 0 && (cfg.Storage.ResultDownloadTrafficLimit < 819200 || cfg.Storage.ResultDownloadTrafficLimit > 838860800) {
		return fmt.Errorf("RESULT_DOWNLOAD_TRAFFIC_LIMIT_BPS must be between 819200 and 838860800")
	}
	for _, proxy := range cfg.Server.TrustedProxies {
		if net.ParseIP(proxy) != nil {
			continue
		}
		if _, _, err := net.ParseCIDR(proxy); err != nil {
			return fmt.Errorf("TRUSTED_PROXIES contains invalid IP or CIDR %q", proxy)
		}
	}
	if cfg.Server.Mode == "release" {
		if err := ValidateJWTSecret(cfg.JWT.Secret); err != nil {
			return fmt.Errorf("JWT configuration error: %w", err)
		}
		if err := ValidateReleaseCORSOrigins(cfg.Server.AllowedOrigins); err != nil {
			return err
		}
		if !cfg.JWT.CookieSecure {
			return fmt.Errorf("JWT_COOKIE_SECURE must be true in release mode")
		}
	}
	if cfg.ExternalAuth.Enabled && cfg.ExternalAuth.SharedSecret == "" {
		return fmt.Errorf("EXTERNAL_AUTH_SHARED_SECRET must be set when external auth is enabled")
	}
	if cfg.Server.Mode == "release" && cfg.ExternalAuth.Enabled {
		if err := ValidateSharedSecret("EXTERNAL_AUTH_SHARED_SECRET", cfg.ExternalAuth.SharedSecret); err != nil {
			return err
		}
	}
	if cfg.Overlay.Enabled {
		if strings.TrimSpace(cfg.Overlay.BaseURL) == "" {
			return fmt.Errorf("OVERLAY_BASE_URL must be set when overlay is enabled")
		}
		if cfg.Overlay.SharedSecret == "" {
			return fmt.Errorf("OVERLAY_SHARED_SECRET must be set when overlay is enabled")
		}
		if cfg.Server.Mode == "release" {
			if err := ValidateSharedSecret("OVERLAY_SHARED_SECRET", cfg.Overlay.SharedSecret); err != nil {
				return err
			}
		}
	}
	if cfg.Sepiida.Enabled {
		if cfg.Sepiida.FirstReportTimeout <= 0 {
			return fmt.Errorf("SEPIIDA_FIRST_REPORT_TIMEOUT must be positive")
		}
		if cfg.Sepiida.QueryGracePeriod < 0 {
			return fmt.Errorf("SEPIIDA_QUERY_GRACE_PERIOD must not be negative")
		}
		if strings.TrimSpace(cfg.Sepiida.QueryKey) != "" {
			if err := ValidateAbsoluteServiceURL("SEPIIDA_URL", cfg.Sepiida.ServerURL); err != nil {
				return err
			}
		}
		if cfg.Server.Mode == "release" {
			if strings.TrimSpace(cfg.Sepiida.QueryKey) == "" {
				return fmt.Errorf("SEPIIDA_QUERY_KEY must be set when Sepiida is enabled in release mode")
			}
			if err := ValidateSharedSecret("SEPIIDA_QUERY_KEY", cfg.Sepiida.QueryKey); err != nil {
				return err
			}
		}
	}
	if cfg.LLM.Enabled {
		if strings.TrimSpace(cfg.LLM.BaseURL) == "" {
			return fmt.Errorf("LLM_BASE_URL must be set when LLM is enabled")
		}
		if strings.TrimSpace(cfg.LLM.APIKey) == "" {
			return fmt.Errorf("LLM_API_KEY must be set when LLM is enabled")
		}
		if cfg.Server.Mode == "release" {
			if err := ValidateReleaseHTTPSURL("LLM_BASE_URL", cfg.LLM.BaseURL); err != nil {
				return err
			}
		}
	}
	if err := ValidateDatabaseTLS(cfg.Database.DSN); err != nil {
		return err
	}
	if cfg.Storage.BAMRetentionDays != 0 && cfg.Storage.BAMRetentionDays != 7 {
		return fmt.Errorf("BAM_RETENTION_DAYS must be 0 or 7")
	}
	if cfg.Storage.BAMCleanupEnabled && (cfg.Storage.BAMRetentionDays != 7 || cfg.Storage.Provider != "s3") {
		return fmt.Errorf("BAM cleanup requires the 7-day policy and COS/S3 storage")
	}
	if cfg.Storage.RetentionDays < 0 {
		return fmt.Errorf("DATA_RETENTION_DAYS must be zero or greater")
	}
	if cfg.Storage.Provider == "s3" {
		if strings.TrimSpace(cfg.Storage.S3Bucket) == "" {
			return fmt.Errorf("S3_BUCKET must be set when STORAGE_PROVIDER=s3")
		}
		if (cfg.Storage.S3AccessKey == "") != (cfg.Storage.S3SecretKey == "") {
			return fmt.Errorf("S3_ACCESS_KEY and S3_SECRET_KEY must be configured together")
		}
		if cfg.Storage.S3Endpoint != "" {
			if err := ValidateAbsoluteServiceURL("S3_ENDPOINT", cfg.Storage.S3Endpoint); err != nil {
				return err
			}
		}
		if cfg.Storage.S3PublicEndpoint != "" {
			if err := ValidateAbsoluteServiceURL("S3_PUBLIC_ENDPOINT", cfg.Storage.S3PublicEndpoint); err != nil {
				return err
			}
			if cfg.Server.Mode == "release" {
				if err := ValidateReleaseHTTPSURL("S3_PUBLIC_ENDPOINT", cfg.Storage.S3PublicEndpoint); err != nil {
					return err
				}
			}
		}
	}
	if cfg.IGV.ReferenceProxyBaseURL != "" {
		if err := ValidateAbsoluteServiceURL("IGV_REFERENCE_PROXY_BASE_URL", cfg.IGV.ReferenceProxyBaseURL); err != nil {
			return err
		}
		if cfg.Server.Mode == "release" {
			if err := ValidateReleaseHTTPSURL("IGV_REFERENCE_PROXY_BASE_URL", cfg.IGV.ReferenceProxyBaseURL); err != nil {
				return err
			}
		}
	}
	if err := validateIGVReferenceConfig("IGV_HG19", cfg.IGV.HG19, cfg.Server.Mode); err != nil {
		return err
	}
	if err := validateIGVReferenceConfig("IGV_HG38", cfg.IGV.HG38, cfg.Server.Mode); err != nil {
		return err
	}
	if cfg.Task.DefaultExecutor == "cvm_spot" {
		if !cfg.Overlay.Enabled {
			return fmt.Errorf("OVERLAY_ENABLED must be true when DEFAULT_EXECUTOR=cvm_spot")
		}
		if cfg.Storage.Provider != "s3" {
			return fmt.Errorf("STORAGE_PROVIDER must be cos or s3 when DEFAULT_EXECUTOR=cvm_spot")
		}
		if cfg.Overlay.FailOpen {
			return fmt.Errorf("OVERLAY_FAIL_OPEN must be false when DEFAULT_EXECUTOR=cvm_spot")
		}
		if strings.TrimSpace(cfg.ExternalAuth.CallbackSecret) == "" {
			return fmt.Errorf("CVM_CALLBACK_SECRET must be set when DEFAULT_EXECUTOR=cvm_spot")
		}
		if cfg.ExternalAuth.CallbackSecret == cfg.ExternalAuth.SharedSecret {
			return fmt.Errorf("CVM_CALLBACK_SECRET must be distinct from EXTERNAL_AUTH_SHARED_SECRET")
		}
		if cfg.Server.Mode == "release" {
			if err := ValidateSharedSecret("CVM_CALLBACK_SECRET", cfg.ExternalAuth.CallbackSecret); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateIGVReferenceConfig(prefix string, ref IGVReferenceConfig, mode string) error {
	values := map[string]string{
		prefix + "_FASTA_URL":            ref.FASTAURL,
		prefix + "_FAI_URL":              ref.FAIURL,
		prefix + "_ALIAS_URL":            ref.AliasURL,
		prefix + "_CYTOBAND_URL":         ref.CytobandURL,
		prefix + "_GENE_TRACK_URL":       ref.GeneTrackURL,
		prefix + "_GENE_TRACK_INDEX_URL": ref.GeneTrackIndexURL,
	}
	for name, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if err := ValidateAbsoluteServiceURL(name, value); err != nil {
			return err
		}
		if mode == "release" {
			if err := ValidateReleaseHTTPSURL(name, value); err != nil {
				return err
			}
		}
	}
	if (strings.TrimSpace(ref.FASTAURL) == "") != (strings.TrimSpace(ref.FAIURL) == "") {
		return fmt.Errorf("%s_FASTA_URL and %s_FAI_URL must be configured together", prefix, prefix)
	}
	if (strings.TrimSpace(ref.GeneTrackURL) == "") != (strings.TrimSpace(ref.GeneTrackIndexURL) == "") {
		return fmt.Errorf("%s_GENE_TRACK_URL and %s_GENE_TRACK_INDEX_URL must be configured together", prefix, prefix)
	}
	return nil
}

func ValidateDatabaseTLS(dsn string) error {
	host, sslmode := dsnHostAndSSLMode(dsn)
	if host == "" || isLocalDatabaseHost(host) {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(sslmode)) {
	case "require", "verify-ca", "verify-full":
		return nil
	default:
		return fmt.Errorf("DB_DSN for remote host %q must use sslmode=require (or verify-ca/verify-full)", host)
	}
}

func dsnHostAndSSLMode(dsn string) (host, sslmode string) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return "", ""
	}
	if strings.Contains(dsn, "://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", ""
		}
		return u.Hostname(), u.Query().Get("sslmode")
	}
	for _, field := range strings.Fields(dsn) {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "host":
			host = value
		case "sslmode":
			sslmode = value
		}
	}
	return host, sslmode
}

func isLocalDatabaseHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" || h == "postgres" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return !strings.Contains(h, ".")
}

func ValidateAbsoluteServiceURL(name, rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%s must be a valid absolute URL", name)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not include user info", name)
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%s must use http or https", name)
	}
	return nil
}

func ValidateSharedSecret(name, secret string) error {
	if len(strings.TrimSpace(secret)) < 32 {
		return fmt.Errorf("%s must be at least 32 characters in release mode", name)
	}
	lower := strings.ToLower(secret)
	if strings.Contains(lower, "change") || strings.Contains(lower, "secret") || strings.Contains(lower, "default") {
		return fmt.Errorf("%s appears to be a default value; please set a strong random secret", name)
	}
	return nil
}

func ValidateJWTSecret(secret string) error {
	if secret == "" {
		return fmt.Errorf("JWT_SECRET must not be empty in release mode")
	}
	if len(secret) < 32 {
		return fmt.Errorf("JWT_SECRET must be at least 32 characters in release mode")
	}
	lower := strings.ToLower(secret)
	if strings.Contains(lower, "change-in-production") ||
		strings.Contains(lower, "secret-key") ||
		strings.Contains(lower, "default") {
		return fmt.Errorf("JWT_SECRET appears to be a default value; please set a strong secret in production")
	}
	return nil
}

func ValidateReleaseHTTPSURL(name, rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("%s must be a valid absolute URL in release mode", name)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not include user info in release mode", name)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("%s must use https in release mode", name)
	}
	if strings.EqualFold(u.Hostname(), "localhost") {
		return fmt.Errorf("%s host is not allowed in release mode", name)
	}
	return nil
}

func ValidateReleaseCORSOrigins(origins string) error {
	parts := SplitComma(origins)
	if len(parts) == 0 {
		return fmt.Errorf("CORS_ALLOWED_ORIGINS must be set in release mode")
	}
	for _, origin := range parts {
		if origin == "*" || strings.Contains(origin, "*") {
			return fmt.Errorf("CORS_ALLOWED_ORIGINS must not contain wildcards in release mode")
		}
		u, err := url.Parse(origin)
		if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("CORS_ALLOWED_ORIGINS contains invalid origin %q", origin)
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return fmt.Errorf("CORS_ALLOWED_ORIGINS must use https origins in release mode")
		}
	}
	return nil
}
