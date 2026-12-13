package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/gin-gonic/gin"
)

type sampleSomaticPlugin struct {
	BasePlugin
	cliCalled bool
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
