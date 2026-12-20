package controller

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
)

// ArtcraftRouteMappingOption stores the Artcraft inference path → task plugin
// route mapping. The general option API validates the value first, so this
// only normalizes and writes it.
func ArtcraftRouteMappingOption(value string) error {
	mappings := setting.NormalizeArtcraftRouteMappings(setting.ParseArtcraftRouteMappings(value))
	return model.UpdateOption(setting.ArtcraftRouteMappingsKey, artcraftMappingsJSON(mappings))
}

// ValidateArtcraftRouteMappings is the validation the general option API runs
// before an Artcraft route mapping is stored.
func ValidateArtcraftRouteMappings(value string) error {
	mappings := setting.NormalizeArtcraftRouteMappings(setting.ParseArtcraftRouteMappings(value))
	if issues := artcraftRouteMappingIssues(mappings); len(issues) > 0 {
		return common.NewMessage(strings.Join(issues, "; "))
	}
	return nil
}

// GetArtcraftRouteMappings returns the current mappings and the routes the
// installed task plugins declare, for the admin configuration page.
func GetArtcraftRouteMappings(c *gin.Context) {
	common.ApiSuccess(c, gin.H{
		"mappings": setting.GetArtcraftRouteMappings(),
		"plugins":  artcraftMappingPluginRoutes(),
	})
}

// UpdateArtcraftRouteMappings replaces the mappings. Every entry is checked
// against the task plugins (and their submit routes) that are installed now.
func UpdateArtcraftRouteMappings(c *gin.Context) {
	var req struct {
		Mappings []setting.ArtcraftRouteMapping `json:"mappings"`
	}
	if err := common.DecodeJson(c.Request.Body, &req); err != nil {
		common.ApiErrorT(c, "Invalid route mapping parameters")
		return
	}
	mappings := setting.NormalizeArtcraftRouteMappings(req.Mappings)
	if issues := artcraftRouteMappingIssues(mappings); len(issues) > 0 {
		common.ApiErrorMsg(c, strings.Join(issues, "; "))
		return
	}
	if err := model.UpdateOption(setting.ArtcraftRouteMappingsKey, artcraftMappingsJSON(mappings)); err != nil {
		common.ApiError(c, err)
		return
	}
	common.ApiSuccess(c, mappings)
}

func artcraftMappingsJSON(mappings []setting.ArtcraftRouteMapping) string {
	encoded, err := common.Marshal(mappings)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// artcraftRouteMappingIssues checks every mapping names an installed, enabled
// plugin and a submit route that plugin declares.
func artcraftRouteMappingIssues(mappings []setting.ArtcraftRouteMapping) []string {
	generation := jsplugin.DefaultRegistry.Generation()
	issues := make([]string, 0)
	for _, mapping := range mappings {
		if generation == nil {
			break
		}
		plugin, ok := generation.Get(mapping.PluginKey)
		if !ok || plugin == nil {
			issues = append(issues, "The task plugin \""+mapping.PluginKey+"\" is not installed or enabled")
			continue
		}
		declared := false
		for _, binding := range jsplugin.PluginRouteBindings(plugin) {
			if binding.Route.Path == mapping.RoutePath && strings.ToUpper(binding.Route.Method) == http.MethodPost && binding.Route.Type == jsplugin.RouteTypeSubmit {
				declared = true
				break
			}
		}
		if !declared {
			issues = append(issues, "The plugin \""+mapping.PluginKey+"\" declares no POST submit route \""+mapping.RoutePath+"\"")
		}
	}
	return issues
}

// artcraftMappingPluginRoutes lists the submit routes of every installed task
// plugin, so the admin page can build the mapping without reading source.
func artcraftMappingPluginRoutes() []gin.H {
	generation := jsplugin.DefaultRegistry.Generation()
	out := make([]gin.H, 0)
	if generation == nil {
		return out
	}
	for _, plugin := range generation.Plugins() {
		routes := make([]gin.H, 0)
		for _, binding := range jsplugin.PluginRouteBindings(plugin) {
			if strings.ToUpper(binding.Route.Method) != http.MethodPost || binding.Route.Type != jsplugin.RouteTypeSubmit {
				continue
			}
			routes = append(routes, gin.H{"method": binding.Route.Method, "path": binding.Route.Path})
		}
		if len(routes) == 0 {
			continue
		}
		out = append(out, gin.H{
			"key":    plugin.Meta.Key,
			"name":   plugin.Meta.Name,
			"models": plugin.Meta.Models,
			"routes": routes,
		})
	}
	return out
}
