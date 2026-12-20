package setting

import (
	"sort"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// ArtcraftRouteMappingsKey stores the admin-configurable mapping from
// Artcraft's /v1/generate/* inference paths to the native routes declared by
// installed task plugins.
const ArtcraftRouteMappingsKey = "ArtcraftRouteMappings"

// ArtcraftRouteMapping maps one Artcraft inference path onto a task plugin's
// native route. InferencePath may end in "*" to match a subtree.
type ArtcraftRouteMapping struct {
	InferencePath string `json:"inference_path"`
	PluginKey     string `json:"plugin_key"`
	RoutePath     string `json:"route_path"`
	Method        string `json:"method"`
}

func ParseArtcraftRouteMappings(raw string) []ArtcraftRouteMapping {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []ArtcraftRouteMapping{}
	}
	var mappings []ArtcraftRouteMapping
	if err := common.Unmarshal([]byte(raw), &mappings); err != nil {
		return []ArtcraftRouteMapping{}
	}
	if mappings == nil {
		return []ArtcraftRouteMapping{}
	}
	return mappings
}

// GetArtcraftRouteMappings returns the stored mappings, newest config wins per
// inference path, ordered so the most specific path is matched first.
func GetArtcraftRouteMappings() []ArtcraftRouteMapping {
	common.OptionMapRWMutex.RLock()
	raw := ""
	if common.OptionMap != nil {
		raw = common.OptionMap[ArtcraftRouteMappingsKey]
	}
	common.OptionMapRWMutex.RUnlock()
	return NormalizeArtcraftRouteMappings(ParseArtcraftRouteMappings(raw))
}

// NormalizeArtcraftRouteMappings trims fields, drops incomplete entries,
// de-duplicates by inference path (last one wins) and sorts longest-first so a
// specific path beats a wildcard that also matches.
func NormalizeArtcraftRouteMappings(mappings []ArtcraftRouteMapping) []ArtcraftRouteMapping {
	byPath := make(map[string]ArtcraftRouteMapping, len(mappings))
	order := make([]string, 0, len(mappings))
	for _, mapping := range mappings {
		mapping.InferencePath = normalizeArtcraftPath(mapping.InferencePath)
		mapping.PluginKey = strings.TrimSpace(mapping.PluginKey)
		mapping.RoutePath = normalizeArtcraftPath(mapping.RoutePath)
		mapping.Method = strings.ToUpper(strings.TrimSpace(mapping.Method))
		if mapping.Method == "" {
			mapping.Method = "POST"
		}
		if mapping.InferencePath == "" || mapping.PluginKey == "" || mapping.RoutePath == "" {
			continue
		}
		if _, exists := byPath[mapping.InferencePath]; !exists {
			order = append(order, mapping.InferencePath)
		}
		byPath[mapping.InferencePath] = mapping
	}
	out := make([]ArtcraftRouteMapping, 0, len(byPath))
	for _, path := range order {
		out = append(out, byPath[path])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if len(out[i].InferencePath) != len(out[j].InferencePath) {
			return len(out[i].InferencePath) > len(out[j].InferencePath)
		}
		return out[i].InferencePath < out[j].InferencePath
	})
	return out
}

func normalizeArtcraftPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if !strings.HasPrefix(value, "/") {
		value = "/" + value
	}
	value = strings.TrimSuffix(value, "/")
	if value == "" {
		return "/"
	}
	return value
}

// SetArtcraftRouteMappingsForTest replaces the mappings in memory only. Tests
// use it so they need no database.
func SetArtcraftRouteMappingsForTest(mappings []ArtcraftRouteMapping) error {
	encoded, err := common.Marshal(NormalizeArtcraftRouteMappings(mappings))
	if err != nil {
		return err
	}
	common.OptionMapRWMutex.Lock()
	if common.OptionMap == nil {
		common.OptionMap = make(map[string]string)
	}
	common.OptionMap[ArtcraftRouteMappingsKey] = string(encoded)
	common.OptionMapRWMutex.Unlock()
	return nil
}
