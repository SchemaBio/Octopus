// Example minimal-plugin demonstrates how a new SchemaBio product backend
// (such as ZhiJi somatic) embeds the Octopus core framework and registers a
// domain plugin to produce a single standalone Go binary.
package main

import (
	"fmt"
	"net/http"
	"os"

	"github.com/SchemaBio/Octopus/pkg/app"
	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/resultengine"
	"github.com/SchemaBio/Octopus/pkg/taskengine"
	"github.com/gin-gonic/gin"
)

type examplePlugin struct {
	app.BasePlugin
}

func (*examplePlugin) Name() string    { return "zhiji-example" }
func (*examplePlugin) Product() string { return "somatic" }

func (*examplePlugin) ConfigDefaults() config.Defaults {
	return config.Defaults{
		Product:     "somatic",
		DefaultDSN:  "host=localhost user=zhiji password=zhiji dbname=zhiji port=5432 sslmode=disable TimeZone=Asia/Shanghai",
		TemplateDir: "/data/templates/somatic",
		JWTIssuer:   "zhiji",
	}
}

func (*examplePlugin) ResultProfile() resultengine.DomainProfile {
	return resultengine.DefaultProfile{
		AllowedTables: map[string]bool{
			"somatic-snv": true,
			"somatic-cnv": true,
			"fusion":      true,
		},
	}
}

func (*examplePlugin) TaskHooks(_ *app.CoreDeps) taskengine.DomainHooks {
	return taskengine.BaseHooks{ProductName: "somatic"}
}

func (*examplePlugin) RegisterRoutes(_ *gin.Engine, v1 *gin.RouterGroup, deps *app.CoreDeps) error {
	v1.GET("/domain/status", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"service": "zhiji-example",
			"product": deps.Config.Product,
		})
	})
	return nil
}

func main() {
	if err := app.New(&examplePlugin{}).Run(os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
		os.Exit(1)
	}
}
