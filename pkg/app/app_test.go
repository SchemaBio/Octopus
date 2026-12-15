package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	airuntime "github.com/SchemaBio/Octopus/pkg/ai/runtime"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/gin-gonic/gin"
)

type sampleSomaticPlugin struct {
	BasePlugin
	cliCalled    bool
	aiConfigured bool
}

func (p *sampleSomaticPlugin) ConfigureAI(rt *airuntime.Runtime, _ *CoreDeps) error {
	p.aiConfigured = rt != nil
	return nil
}

func (p *sampleSomaticPlugin) Name() string    { return "zhiji" }
func (p *sampleSomaticPlugin) Product() string { return "somatic" }
func (p *sampleSomaticPlugin) RegisterCLICommands(cli *CLIRegistry) {
	cli.Register("ping-cli", func(args []string) error {
		p.cliCalled = true
		return nil
	})
}
func (p *sampleSomaticPlugin) RegisterRoutes(_ *gin.Engine, v1 *gin.RouterGroup, deps *CoreDeps) error {
	v1.GET("/somatic/info", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"product": deps.Config.Product})
	})
	return nil
}

func TestAppPluginRouterAndCLIDispatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	plugin := &sampleSomaticPlugin{}
	application := New(plugin)

	if err := application.Run([]string{"zhiji-server", "ping-cli"}); err != nil {
		t.Fatalf("CLI dispatch failed: %v", err)
	}
	if !plugin.cliCalled {
		t.Fatal("expected registered CLI command to execute")
	}

	cfg := config.Load(config.Defaults{Product: "somatic"})
	cfg.Server.Mode = gin.TestMode
	deps, err := application.BuildDeps(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("BuildDeps: %v", err)
	}
	r, err := application.BuildRouter(deps)
	if err != nil {
		t.Fatalf("BuildRouter: %v", err)
	}

	// Verify /health reports plugin service and product
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", w.Code)
	}
	var health map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &health)
	if health["service"] != "zhiji" || health["product"] != "somatic" {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// Verify plugin-mounted route
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/somatic/info", nil)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 on plugin route, got %d", w2.Code)
	}
}

func TestSinglePortWebUpstreamProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var seenPath, seenHost, seenProto, seenMethod string
	webUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenPath = r.URL.Path
		seenHost = r.Host
		seenProto = r.Header.Get("X-Forwarded-Proto")
		w.Header().Set("X-Web-Origin", "nextjs-internal")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("web:" + r.URL.Path))
	}))
	defer webUpstream.Close()

	plugin := &sampleSomaticPlugin{}
	application := New(plugin)
	cfg := config.Load(config.Defaults{Product: "somatic"})
	cfg.Server.Mode = gin.TestMode
	cfg.Server.WebUpstreamURL = webUpstream.URL

	deps, err := application.BuildDeps(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("BuildDeps: %v", err)
	}
	handler, err := application.BuildHTTPHandler(deps)
	if err != nil {
		t.Fatalf("BuildHTTPHandler: %v", err)
	}

	// 1. /health and /api/* stay on Go backend (never forwarded to web upstream)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/health", http.StatusOK},
		{"/api/v1/somatic/info", http.StatusOK},
		{"/api/v1/does-not-exist", http.StatusNotFound},
	} {
		seenPath = ""
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("GET %s: got %d, want %d", tc.path, w.Code, tc.want)
		}
		if seenPath != "" {
			t.Fatalf("GET %s leaked to web upstream", tc.path)
		}
	}

	// 2. Frontend pages proxy to web upstream with original Host and X-Forwarded-Proto
	req := httptest.NewRequest(http.MethodGet, "http://yijian.example.test:3001/login", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.String() != "web:/login" {
		t.Fatalf("GET /login: code=%d body=%q", w.Code, w.Body.String())
	}
	if seenHost != "yijian.example.test:3001" {
		t.Fatalf("expected preserved Host yijian.example.test:3001, got %q", seenHost)
	}
	if seenProto != "https" {
		t.Fatalf("expected preserved X-Forwarded-Proto https, got %q", seenProto)
	}

	// 3. Non-API POST (e.g. Next.js Server Action or /reference-api/*) with session
	// cookie must bypass Gin's API CSRF middleware and reach the web upstream.
	postReq := httptest.NewRequest(http.MethodPost, "http://localhost:3000/reference-api/assessment/abc", nil)
	postReq.AddCookie(&http.Cookie{Name: "access_token", Value: "session-token"})
	wPost := httptest.NewRecorder()
	handler.ServeHTTP(wPost, postReq)
	if wPost.Code != http.StatusOK || seenMethod != http.MethodPost || seenPath != "/reference-api/assessment/abc" {
		t.Fatalf("POST /reference-api/assessment/abc failed: code=%d method=%s path=%s", wPost.Code, seenMethod, seenPath)
	}
}

func TestWrapWebUpstreamValidation(t *testing.T) {
	noop := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for _, bad := range []string{
		"ftp://127.0.0.1:3001",
		"127.0.0.1:3001",
		"http://",
		"http://user:pass@127.0.0.1:3001",
		"http://127.0.0.1:3001?foo=bar",
	} {
		if _, err := WrapWebUpstream(noop, bad); err == nil {
			t.Fatalf("expected validation error for WEB_UPSTREAM_URL=%q", bad)
		}
	}
}

func TestAppAIPluginWiring(t *testing.T) {
	gin.SetMode(gin.TestMode)
	key, err := secure.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	plugin := &sampleSomaticPlugin{}
	application := New(plugin)
	cfg := config.Load(config.Defaults{Product: "somatic"})
	cfg.Server.Mode = gin.TestMode
	cfg.AI.Enabled = true
	cfg.AI.MasterKey = key
	cfg.AI.StoreDriver = "sqlite"
	cfg.AI.SQLitePath = filepath.Join(t.TempDir(), "app-ai.db")

	deps, err := application.BuildDeps(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("BuildDeps with AI enabled failed: %v", err)
	}
	if deps.AI == nil || !plugin.aiConfigured {
		t.Fatalf("expected AI runtime to be wired and ConfigureAI invoked: ai=%v configured=%v", deps.AI != nil, plugin.aiConfigured)
	}
	if err := deps.AI.Start(context.Background()); err != nil {
		t.Fatalf("AI runtime Start failed: %v", err)
	}
	defer deps.AI.Close()
}
