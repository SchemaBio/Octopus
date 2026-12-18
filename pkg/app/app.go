// Package app implements the Octopus unified kernel framework and domain plugin
// registration model. Product backends (YiJian germline, ZhiJi somatic) implement
// Plugin and run as a single compiled Go binary via app.New(plugin).Run(os.Args).
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	airuntime "github.com/SchemaBio/Octopus/pkg/ai/runtime"
	"github.com/SchemaBio/Octopus/pkg/auth"
	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/SchemaBio/Octopus/pkg/database"
	"github.com/SchemaBio/Octopus/pkg/middleware"
	"github.com/SchemaBio/Octopus/pkg/overlay"
	"github.com/SchemaBio/Octopus/pkg/resultengine"
	"github.com/SchemaBio/Octopus/pkg/retention"
	"github.com/SchemaBio/Octopus/pkg/sepiida"
	"github.com/SchemaBio/Octopus/pkg/storage"
	"github.com/SchemaBio/Octopus/pkg/taskengine"
	"github.com/SchemaBio/Octopus/pkg/users"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// CLICommand executes an administrative subcommand (e.g. bam-retention, results-import).
type CLICommand func(args []string) error

// CLIRegistry holds named subcommands invoked before HTTP server startup.
type CLIRegistry struct {
	commands map[string]CLICommand
}

func NewCLIRegistry() *CLIRegistry {
	return &CLIRegistry{commands: make(map[string]CLICommand)}
}

func (r *CLIRegistry) Register(name string, cmd CLICommand) {
	if r == nil || name == "" || cmd == nil {
		return
	}
	r.commands[name] = cmd
}

func (r *CLIRegistry) Lookup(name string) (CLICommand, bool) {
	if r == nil {
		return nil, false
	}
	cmd, ok := r.commands[name]
	return cmd, ok
}

// CoreDeps bundles all explicit, framework-managed dependencies injected into a Plugin.
// There is zero hidden package-global database state.
type CoreDeps struct {
	Config                 *config.Config
	DB                     *gorm.DB
	Overlay                *overlay.Client
	Sepiida                *sepiida.Client
	Storage                *storage.S3Client
	RetentionTracker       *retention.Tracker
	ResultEngine           *resultengine.Engine
	TaskEngine             *taskengine.Engine
	AI                     *airuntime.Runtime
	JWT                    *auth.JWTService
	Permissions            *auth.PermissionSet
	Users                  *users.Service
	AuthMiddleware         gin.HandlerFunc
	OptionalAuthMiddleware gin.HandlerFunc
}

// Plugin defines the contract implemented by each SchemaBio product backend
// (e.g. YiJian germline plugin, ZhiJi somatic plugin).
type Plugin interface {
	// Name returns the human-readable product service name (e.g. "yijian").
	Name() string
	// Product returns the canonical Cuttlefish product key (e.g. "germline", "somatic").
	Product() string
	// ConfigDefaults supplies product-specific default DSN, template dir, and JWT issuer.
	ConfigDefaults() config.Defaults
	// Permissions returns the canonical list of self-hosted business permissions.
	Permissions() []string
	// PermissionEnforcer returns an optional self-hosted route permission middleware check.
	PermissionEnforcer(db *gorm.DB) middleware.BusinessPermissionEnforcer
	// Models returns domain-specific GORM models to AutoMigrate alongside CoreModels.
	Models() []interface{}
	// PreMigrate runs idempotent domain pre-migration hooks before AutoMigrate.
	PreMigrate(db *gorm.DB) error
	// PostMigrate runs idempotent domain post-migration hooks after AutoMigrate.
	PostMigrate(db *gorm.DB) error
	// ResultProfile supplies the product's Parquet query/export/assessment DomainProfile.
	ResultProfile() resultengine.DomainProfile
	// TaskHooks supplies domain hooks for generic task execution and Sepiida sync.
	TaskHooks(deps *CoreDeps) taskengine.DomainHooks
	// RegisterCLICommands registers optional CLI maintenance commands.
	RegisterCLICommands(cli *CLIRegistry)
	// RegisterRoutes mounts product routes onto /api/v1 (or replaces the router via BuildCustomRouter if needed).
	RegisterRoutes(r *gin.Engine, v1 *gin.RouterGroup, deps *CoreDeps) error
	// StartWorkers launches background product goroutines and returns shutdown wait callbacks.
	StartWorkers(ctx context.Context, deps *CoreDeps) ([]func(), error)
}

// BasePlugin provides no-op defaults so products only override what they need.
type BasePlugin struct{}

// AIPlugin is an optional interface implemented by products that register domain
// AI engines, retrievers, or billing usage reporters on Octopus's embedded AI Runtime.
type AIPlugin interface {
	ConfigureAI(rt *airuntime.Runtime, deps *CoreDeps) error
}

func (BasePlugin) ConfigDefaults() config.Defaults                               { return config.Defaults{} }
func (BasePlugin) Permissions() []string                                         { return nil }
func (BasePlugin) PermissionEnforcer(*gorm.DB) middleware.BusinessPermissionEnforcer { return nil }
func (BasePlugin) Models() []interface{}                                         { return nil }
func (BasePlugin) PreMigrate(*gorm.DB) error                                     { return nil }
func (BasePlugin) PostMigrate(*gorm.DB) error                                    { return nil }
func (BasePlugin) ResultProfile() resultengine.DomainProfile                     { return resultengine.DefaultProfile{} }
func (BasePlugin) TaskHooks(*CoreDeps) taskengine.DomainHooks                    { return nil }
func (BasePlugin) RegisterCLICommands(*CLIRegistry)                              {}
func (BasePlugin) RegisterRoutes(*gin.Engine, *gin.RouterGroup, *CoreDeps) error { return nil }
func (BasePlugin) StartWorkers(context.Context, *CoreDeps) ([]func(), error)     { return nil, nil }

const (
	DefaultReadHeaderTimeout = 10 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
	DefaultShutdownTimeout   = 30 * time.Second
	DefaultMaxHeaderBytes    = 64 << 10
	DefaultRequestTimeout    = 60 * time.Second
)

// NewHTTPServer builds an HTTP server configured with Slowloris protection and
// per-route timeout middleware that leaves large upload/download paths unbounded.
func NewHTTPServer(addr string, handler http.Handler) *http.Server {
	return newRawHTTPServer(addr, middleware.TimeoutExceptLongRunning(handler, DefaultRequestTimeout))
}

func newRawHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: DefaultReadHeaderTimeout,
		IdleTimeout:       DefaultIdleTimeout,
		MaxHeaderBytes:    DefaultMaxHeaderBytes,
	}
}

// ServeHTTPServer serves listener until ctx is cancelled, draining active requests cleanly.
func ServeHTTPServer(ctx context.Context, server *http.Server, listener net.Listener) error {
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()

	select {
	case err := <-errCh:
		return normalizeServerError(err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), DefaultShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		closeErr := server.Close()
		serveErr := normalizeServerError(<-errCh)
		return errors.Join(fmt.Errorf("graceful shutdown: %w", err), closeErr, serveErr)
	}
	return normalizeServerError(<-errCh)
}

func normalizeServerError(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// App is the Octopus unified application kernel hosting a single product Plugin.
type App struct {
	plugin Plugin
	cli    *CLIRegistry
}

// New constructs an Octopus application host for plugin.
func New(plugin Plugin) *App {
	cli := NewCLIRegistry()
	if plugin != nil {
		plugin.RegisterCLICommands(cli)
	}
	return &App{plugin: plugin, cli: cli}
}

// BuildDeps assembles all explicit core framework dependencies from cfg and db.
func (a *App) BuildDeps(ctx context.Context, cfg *config.Config, db *gorm.DB) (*CoreDeps, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is required")
	}
	prod := cfg.Product
	if prod == "" && a.plugin != nil {
		prod = a.plugin.Product()
		cfg.Product = prod
	}
	if cfg.Overlay.Product == "" {
		cfg.Overlay.Product = prod
	}

	ovClient := overlay.NewClient(overlay.ClientConfig{
		Enabled:           cfg.Overlay.Enabled,
		BaseURL:           cfg.Overlay.BaseURL,
		SharedSecret:      cfg.Overlay.SharedSecret,
		Product:           cfg.Overlay.Product,
		Timeout:           cfg.Overlay.Timeout,
		DispatchTimeout:   cfg.Overlay.DispatchTimeout,
		FailOpen:          cfg.Overlay.FailOpen,
		TaskAdmissionPath: cfg.Overlay.TaskAdmissionPath,
		TaskEventPath:     cfg.Overlay.TaskEventPath,
		TaskDispatchPath:  cfg.Overlay.TaskDispatchPath,
		TaskCancelPath:    cfg.Overlay.TaskCancelPath,
	})

	var sepClient *sepiida.Client
	if cfg.Sepiida.Enabled && strings.TrimSpace(cfg.Sepiida.ServerURL) != "" {
		sepClient = sepiida.NewClient(cfg.Sepiida.ServerURL, cfg.Sepiida.QueryKey)
	}

	var s3Client *storage.S3Client
	if cfg.Storage.Provider == "s3" && strings.TrimSpace(cfg.Storage.S3Bucket) != "" {
		var err error
		s3Client, err = storage.NewS3Client(ctx, cfg.Storage, retention.NewGORMStorageGuard(db))
		if err != nil {
			return nil, err
		}
	}

	tracker := retention.NewTracker()
	var profile resultengine.DomainProfile = resultengine.DefaultProfile{}
	var perms []string
	var permEnforcer middleware.BusinessPermissionEnforcer
	if a.plugin != nil {
		if p := a.plugin.ResultProfile(); p != nil {
			profile = p
		}
		perms = a.plugin.Permissions()
		permEnforcer = a.plugin.PermissionEnforcer(db)
	}

	permSet := auth.NewPermissionSet(perms)
	userSvc := users.NewService(db, cfg, permSet)
	authOpts := middleware.AuthOptions{
		Users:              userSvc,
		PermissionEnforcer: permEnforcer,
		OrgResetGuard:      middleware.NewGORMOrgResetGuard(db),
	}

	deps := &CoreDeps{
		Config:                 cfg,
		DB:                     db,
		Overlay:                ovClient,
		Sepiida:                sepClient,
		Storage:                s3Client,
		RetentionTracker:       tracker,
		ResultEngine:           resultengine.New(cfg.ResultQuery.CacheDir, cfg.ResultQuery.AssessmentDir, cfg.ResultQuery.TempDir, resultengine.WithProfile(profile)),
		JWT:                    auth.NewJWTService(cfg.JWT),
		Permissions:            permSet,
		Users:                  userSvc,
		AuthMiddleware:         middleware.JWTAuth(cfg, authOpts),
		OptionalAuthMiddleware: middleware.OptionalJWTAuth(cfg, authOpts),
	}

	var hooks taskengine.DomainHooks = taskengine.BaseHooks{ProductName: prod}
	if a.plugin != nil {
		if h := a.plugin.TaskHooks(deps); h != nil {
			hooks = h
		}
	}
	deps.TaskEngine = taskengine.NewEngine(db, cfg, ovClient, sepClient, hooks)

	aiPlugin, hasAIPlugin := a.plugin.(AIPlugin)
	if cfg.AI.Enabled || (hasAIPlugin && strings.TrimSpace(cfg.AI.MasterKey) != "") {
		policies := map[string]evidence.SourcePolicy{}
		if cfg.AI.SourcePoliciesJSON != "" {
			if err := json.Unmarshal([]byte(cfg.AI.SourcePoliciesJSON), &policies); err != nil {
				return nil, fmt.Errorf("invalid AI source policies: %w", err)
			}
		}
		aiOpts := []airuntime.Option{}
		if db != nil {
			aiOpts = append(aiOpts, airuntime.WithGORMDB(db))
		}
		rt, err := airuntime.New(airuntime.Config{
			Enabled:               cfg.AI.Enabled,
			AIOnly:                cfg.AI.AIOnly,
			AllowPrivateEndpoints: cfg.AI.AllowPrivateEndpoints,
			AllowUnapprovedAI:     cfg.AI.AllowUnapprovedAI,
			RequireRuleApproval:   cfg.AI.RequireRuleApproval,
			AllowFakeIPRetrieval:  cfg.AI.AllowFakeIPRetrieval,
			Simulation:            cfg.AI.Simulation,
			RetentionDays:         cfg.AI.RetentionDays,
			Workers:               cfg.AI.Workers,
			MaxEvidenceBytes:      cfg.AI.MaxEvidenceBytes,
			MasterKey:             cfg.AI.MasterKey,
			StoreDriver:           cfg.AI.StoreDriver,
			SQLitePath:            cfg.AI.SQLitePath,
			ApprovalPublicKey:     cfg.AI.ApprovalPublicKey,
			SourcePolicies:        policies,
		}, aiOpts...)
		if err != nil {
			return nil, fmt.Errorf("initialize AI runtime: %w", err)
		}
		deps.AI = rt
		if hasAIPlugin {
			if err := aiPlugin.ConfigureAI(rt, deps); err != nil {
				return nil, fmt.Errorf("configure plugin AI engines: %w", err)
			}
		}
	}
	return deps, nil
}

// BuildMigrator constructs the canonical single-pass Migrator combining
// Octopus core models with the plugin's PreMigrate, Models, and PostMigrate hooks.
func (a *App) BuildMigrator() *database.Migrator {
	migrator := &database.Migrator{
		Models: coremodel.CoreModels(),
	}
	if a.plugin != nil {
		migrator.PreHooks = append(migrator.PreHooks, a.plugin.PreMigrate)
		migrator.Models = append(migrator.Models, a.plugin.Models()...)
		migrator.PostHooks = append(migrator.PostHooks, a.plugin.PostMigrate)
	}
	return migrator
}

// RunMigrations executes the full migration pipeline (PreMigrate -> deduplicated AutoMigrate -> PostMigrate).
func (a *App) RunMigrations(db *gorm.DB) error {
	return a.BuildMigrator().Run(db)
}

// BuildRouter creates the Gin engine with standard middleware, /health, and plugin routes.
func (a *App) BuildRouter(deps *CoreDeps) (*gin.Engine, error) {
	if deps == nil || deps.Config == nil {
		return nil, fmt.Errorf("core dependencies are required")
	}
	cfg := deps.Config
	gin.SetMode(cfg.Server.Mode)

	r := gin.New()
	if err := r.SetTrustedProxies(cfg.Server.TrustedProxies); err != nil {
		return nil, fmt.Errorf("invalid trusted proxy configuration: %w", err)
	}
	r.Use(middleware.Logger())
	r.Use(middleware.Recovery())
	r.Use(middleware.CORS(&cfg.Server))
	r.Use(middleware.CSRF())
	r.Use(middleware.ResearchPolicy(cfg, deps.RetentionTracker))

	r.GET("/health", func(c *gin.Context) {
		status := http.StatusOK
		dbState := "ok"
		if deps.DB != nil {
			if sqlDB, err := deps.DB.DB(); err != nil || sqlDB.Ping() != nil {
				status = http.StatusServiceUnavailable
				dbState = "unavailable"
			}
		}
		name := "octopus"
		if a.plugin != nil && a.plugin.Name() != "" {
			name = a.plugin.Name()
		}
		c.JSON(status, gin.H{
			"status":   "ok",
			"service":  name,
			"product":  cfg.Product,
			"database": dbState,
		})
	})

	v1 := r.Group("/api/v1")
	if a.plugin != nil {
		if err := a.plugin.RegisterRoutes(r, v1, deps); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// BuildHTTPHandler constructs the root HTTP handler: Gin API routes wrapped
// with request-timeout protection, optionally fronted by the single-port web
// upstream reverse proxy when cfg.Server.WebUpstreamURL is configured.
func (a *App) BuildHTTPHandler(deps *CoreDeps) (http.Handler, error) {
	router, err := a.BuildRouter(deps)
	if err != nil {
		return nil, err
	}
	apiHandler := middleware.TimeoutExceptLongRunning(router, DefaultRequestTimeout)
	return WrapWebUpstream(apiHandler, deps.Config.Server.WebUpstreamURL)
}

// Run executes CLI subcommands if args[1] matches a registered command, or runs
// the full HTTP server lifecycle with migrations, workers, and graceful shutdown.
func (a *App) Run(args []string) error {
	if len(args) > 1 {
		if cmd, ok := a.cli.Lookup(args[1]); ok {
			return cmd(args[2:])
		}
	}

	var defaults config.Defaults
	if a.plugin != nil {
		defaults = a.plugin.ConfigDefaults()
		if defaults.Product == "" {
			defaults.Product = a.plugin.Product()
		}
	}
	cfg := config.Load(defaults)

	if err := config.RequireSecureRuntime(cfg.Server.Mode); err != nil {
		return err
	}

	// Load managed COS/S3 credentials from Cuttlefish overlay when enabled.
	if cfg.IsSaaS() && os.Getenv("SAAS_MANAGED_STORAGE") == "true" {
		if !cfg.Overlay.Enabled {
			return fmt.Errorf("managed storage requires the SaaS overlay")
		}
		ovClient := overlay.NewClient(overlay.ClientConfig{
			Enabled:      cfg.Overlay.Enabled,
			BaseURL:      cfg.Overlay.BaseURL,
			SharedSecret: cfg.Overlay.SharedSecret,
			Product:      cfg.Overlay.Product,
			Timeout:      cfg.Overlay.Timeout,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		managed, err := ovClient.LoadManagedStorage(ctx, cfg.Storage.S3Bucket != "")
		cancel()
		if err != nil {
			return err
		}
		if managed != nil {
			endpoint := "https://cos." + managed.Region + ".myqcloud.com"
			cfg.Storage.S3Bucket = managed.Bucket
			cfg.Storage.S3Region = managed.Region
			cfg.Storage.S3AccessKey = managed.SecretID
			cfg.Storage.S3SecretKey = managed.SecretKey
			cfg.Storage.S3Endpoint = endpoint
			cfg.Storage.S3PublicEndpoint = endpoint
			cfg.Storage.CVMReferenceBucket = managed.ReferenceBucket
		}
	}

	if err := config.ValidateStartup(cfg); err != nil {
		return err
	}

	db, err := database.Open(cfg.Database, cfg.Server.Mode)
	if err != nil {
		return err
	}

	if err := a.RunMigrations(db); err != nil {
		return err
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	deps, err := a.BuildDeps(ctx, cfg, db)
	if err != nil {
		return err
	}

	if os.Getenv("CREATE_DEFAULT_ADMIN") == "true" {
		adminEmail := os.Getenv("DEFAULT_ADMIN_EMAIL")
		if adminEmail == "" {
			adminEmail = "admin@octopus.local"
		}
		adminPassword := os.Getenv("DEFAULT_ADMIN_PASSWORD")
		if adminPassword == "" {
			return fmt.Errorf("DEFAULT_ADMIN_PASSWORD must be set when CREATE_DEFAULT_ADMIN=true")
		}
		if err := auth.ValidateStrongAdminPassword(adminPassword); err != nil {
			return fmt.Errorf("DEFAULT_ADMIN_PASSWORD must be strong when CREATE_DEFAULT_ADMIN=true: %w", err)
		}
		if _, err := deps.Users.CreateDefaultAdmin(adminEmail, adminPassword, "Administrator"); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to create default admin: %v\n", err)
		}
	}

	var waitFns []func()
	if deps.AI != nil {
		if err := deps.AI.Start(ctx); err != nil {
			return fmt.Errorf("start AI runtime: %w", err)
		}
		waitFns = append(waitFns, deps.AI.Close)
	}
	if a.plugin != nil {
		pluginWaits, err := a.plugin.StartWorkers(ctx, deps)
		if err != nil {
			return err
		}
		waitFns = append(waitFns, pluginWaits...)
	}

	handler, err := a.BuildHTTPHandler(deps)
	if err != nil {
		return err
	}

	srv := newRawHTTPServer(":"+cfg.Server.Port, handler)
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		for _, wait := range waitFns {
			if wait != nil {
				wait()
			}
		}
		return fmt.Errorf("failed to listen on %s: %w", srv.Addr, err)
	}
	if cfg.Server.WebUpstreamURL != "" {
		fmt.Printf("Starting %s server (product=%s) on port %s (web upstream: %s)...\n", a.serviceName(), cfg.Product, cfg.Server.Port, cfg.Server.WebUpstreamURL)
	} else {
		fmt.Printf("Starting %s server (product=%s) on port %s...\n", a.serviceName(), cfg.Product, cfg.Server.Port)
	}
	serveErr := ServeHTTPServer(ctx, srv, listener)
	for _, wait := range waitFns {
		if wait != nil {
			wait()
		}
	}
	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
	return serveErr
}

func (a *App) serviceName() string {
	if a.plugin != nil && a.plugin.Name() != "" {
		return a.plugin.Name()
	}
	return "octopus"
}
