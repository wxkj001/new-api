package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestArtcraftInferenceCategory(t *testing.T) {
	cases := map[string]string{
		"/v1/generate/image/multi_function/nano_banana": "image_generation",
		"/v1/generate/video/seedance":                   "video_generation",
		"/v1/generate/audio/suno":                       "audio_generation",
		"/v1/generate/object/meshy":                     "object_generation",
		"/v1/generate/splat/marble":                     "splat_generation",
		"/v1/generate/background_removal/birefnet":      "background_removal",
		"/v1/generate/workflow/comfy":                   "workflow",
	}
	for path, want := range cases {
		assert.Equal(t, want, artcraftInferenceCategory(path), path)
	}
}

// The admin page reads the console response contract ({success, data}), not
// the desktop client's top-level payload, so a missing data field breaks it.
func TestArtcraftRouteMappingsUseConsoleResponseShape(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/artcraft/route_mappings", GetArtcraftRouteMappings)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/artcraft/route_mappings", nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			Mappings []setting.ArtcraftRouteMapping `json:"mappings"`
			Plugins  []map[string]any               `json:"plugins"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Success)
	assert.NotNil(t, resp.Data.Mappings)
	assert.NotNil(t, resp.Data.Plugins)
}

func TestArtcraftJobJSONUsesMappedCategory(t *testing.T) {
	job := &model.ArtcraftJob{
		JobToken:      "job_1",
		InferencePath: "/v1/generate/video/seedance",
		Model:         "seedance-2",
		Status:        model.ArtcraftJobStatusStarted,
		CreatedAt:     1700000000,
		UpdatedAt:     1700000000,
	}
	body := artcraftJobJSON(job)
	request := body["request"].(gin.H)
	assert.Equal(t, "video_generation", request["inference_category"])
	status := body["status"].(gin.H)
	assert.Equal(t, model.ArtcraftJobStatusStarted, status["status"])
	assert.Equal(t, 50, status["progress_percentage"])
	assert.Nil(t, body["maybe_result"])
}

func TestArtcraftJobJSONCompletedResult(t *testing.T) {
	newArtcraftTestDB(t)
	job := &model.ArtcraftJob{
		JobToken:          "job_2",
		InferencePath:     "/v1/generate/image/multi_function/nano_banana",
		Status:            model.ArtcraftJobStatusSucceeded,
		PrimaryMediaToken: "mf_1",
		PrimaryMediaClass: "image",
		CreatedAt:         1700000000,
		UpdatedAt:         1700000010,
		CompletedAt:       1700000010,
	}
	body := artcraftJobJSON(job)
	result := body["maybe_result"].(gin.H)
	assert.Equal(t, "mf_1", result["entity_token"])
	assert.Equal(t, "image", result["entity_type"])
	links := result["media_links"].(gin.H)
	assert.Equal(t, "/v1/media_files/content/mf_1", links["cdn_url"])
	assert.Equal(t, 100, body["status"].(gin.H)["progress_percentage"])
}

func TestArtcraftMediaClassAndTypeFromResult(t *testing.T) {
	assert.Equal(t, "video", artcraftMediaClassFromResult("video_generation", "https://cdn.example/a.mp4?sig=1"))
	assert.Equal(t, "audio", artcraftMediaClassFromResult("audio_generation", "https://cdn.example/a.mp3"))
	assert.Equal(t, "mesh", artcraftMediaClassFromResult("object_generation", "https://cdn.example/a.glb"))
	assert.Equal(t, "splat", artcraftMediaClassFromResult("splat_generation", "https://cdn.example/a.spz"))
	assert.Equal(t, "image", artcraftMediaClassFromResult("image_generation", "data:image/png;base64,AAAA"))
	assert.Equal(t, "mp4", artcraftMediaTypeForClass("video", ""))
	assert.Equal(t, "jpg", artcraftMediaTypeForClass("image", "https://cdn.example/x.jpeg"))
	assert.Equal(t, "png", artcraftMediaTypeForClass("image", "data:image/png;base64,AAAA"))
}

func TestArtcraftJobsListReturnsMappedShape(t *testing.T) {
	model.DB = newArtcraftTestDB(t)
	job := &model.ArtcraftJob{
		JobToken:       "job_list",
		UserId:         7,
		InferencePath:  "/v1/generate/video/seedance",
		Model:          "seedance-2",
		UpstreamTaskId: "task_abc",
		Status:         model.ArtcraftJobStatusStarted,
		CreatedAt:      1700000000,
		UpdatedAt:      1700000000,
	}
	require.NoError(t, model.CreateArtcraftJob(job))
	require.NoError(t, model.DB.Create(&model.Task{
		TaskID:      "task_abc",
		UserId:      7,
		Status:      model.TaskStatusSuccess,
		PrivateData: model.TaskPrivateData{ResultURL: "https://cdn.example/out.mp4"},
	}).Error)

	router := gin.New()
	router.GET("/v1/jobs/session", func(c *gin.Context) {
		c.Set("id", 7)
	}, ArtcraftJobsListSession)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/jobs/session", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Success bool `json:"success"`
		Jobs    []struct {
			JobToken string `json:"job_token"`
			Request  struct {
				InferenceCategory string `json:"inference_category"`
			} `json:"request"`
			Status      map[string]any `json:"status"`
			MaybeResult *struct {
				EntityToken string `json:"entity_token"`
				MediaLinks  struct {
					CDNURL string `json:"cdn_url"`
				} `json:"media_links"`
			} `json:"maybe_result"`
		} `json:"jobs"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.True(t, resp.Success)
	require.Len(t, resp.Jobs, 1)

	got := resp.Jobs[0]
	assert.Equal(t, "job_list", got.JobToken)
	assert.Equal(t, "video_generation", got.Request.InferenceCategory)
	assert.Equal(t, model.ArtcraftJobStatusSucceeded, got.Status["status"])
	assert.Equal(t, float64(100), got.Status["progress_percentage"])
	require.NotNil(t, got.MaybeResult)
	assert.Equal(t, "https://cdn.example/out.mp4", got.MaybeResult.MediaLinks.CDNURL)

	stored, err := model.GetArtcraftJobByToken("job_list")
	require.NoError(t, err)
	assert.Equal(t, model.ArtcraftJobStatusSucceeded, stored.Status)
	assert.NotEmpty(t, stored.PrimaryMediaToken)

	file, err := model.GetArtcraftMediaFileByToken(stored.PrimaryMediaToken)
	require.NoError(t, err)
	assert.Equal(t, "video", file.MediaClass)
	assert.Equal(t, "mp4", file.MediaType)
	assert.True(t, strings.HasPrefix(file.OriginCategory, "gene"))
}

func TestArtcraftJobFailureIsSynced(t *testing.T) {
	model.DB = newArtcraftTestDB(t)
	job := &model.ArtcraftJob{
		JobToken:       "job_fail",
		UserId:         3,
		InferencePath:  "/v1/generate/image/multi_function/nano_banana",
		UpstreamTaskId: "task_fail",
		Status:         model.ArtcraftJobStatusStarted,
		CreatedAt:      1700000000,
	}
	require.NoError(t, model.CreateArtcraftJob(job))
	require.NoError(t, model.DB.Create(&model.Task{
		TaskID:     "task_fail",
		UserId:     3,
		Status:     model.TaskStatusFailure,
		FailReason: `{"error":{"message":"upstream exploded"}}`,
	}).Error)

	syncArtcraftJob(job)

	assert.Equal(t, model.ArtcraftJobStatusFailed, job.Status)
	assert.Equal(t, "upstream exploded", job.FailReason)
	assert.NotZero(t, job.CompletedAt)
}

func TestArtcraftJobSyncIgnoresOtherUsersTasks(t *testing.T) {
	model.DB = newArtcraftTestDB(t)
	job := &model.ArtcraftJob{
		JobToken:       "job_owner",
		UserId:         1,
		InferencePath:  "/v1/generate/image/multi_function/nano_banana",
		UpstreamTaskId: "task_shared",
		Status:         model.ArtcraftJobStatusStarted,
		CreatedAt:      1700000000,
	}
	require.NoError(t, model.CreateArtcraftJob(job))
	require.NoError(t, model.DB.Create(&model.Task{
		TaskID:      "task_shared",
		UserId:      2,
		Status:      model.TaskStatusSuccess,
		PrivateData: model.TaskPrivateData{ResultURL: "https://cdn.example/evil.mp4"},
	}).Error)

	syncArtcraftJob(job)

	assert.Equal(t, model.ArtcraftJobStatusStarted, job.Status)
	assert.Empty(t, job.PrimaryMediaToken)
}

func TestArtcraftMediaFileJSONUsesContentURLForDataURLs(t *testing.T) {
	file := &model.ArtcraftMediaFile{
		Token:      "mf_data",
		MediaClass: "image",
		MediaType:  "png",
		CDNUrl:     "data:image/png;base64,AAAA",
		CreatedAt:  1700000000,
	}
	links := artcraftMediaFileJSON(file)["media_links"].(gin.H)
	assert.Equal(t, "/v1/media_files/content/mf_data", links["cdn_url"])

	file.CDNUrl = "https://cdn.example/out.png"
	links = artcraftMediaFileJSON(file)["media_links"].(gin.H)
	assert.Equal(t, "https://cdn.example/out.png", links["cdn_url"])
}

func TestArtcraftPagination(t *testing.T) {
	page := artcraftPagination(2, 20, true)
	assert.Equal(t, 2, page["page_index"])
	assert.Equal(t, 20, page["page_size"])
	assert.Equal(t, "3", page["maybe_next"])
	assert.Nil(t, artcraftPagination(1, 20, false)["maybe_next"])
}

const artcraftMappingPluginSource = `
export const meta = {
  apiVersion: 1,
  key: "artcraft-test",
  name: "Artcraft Test",
  version: "1.0.0",
  author: {name: "Test"},
  models: ["nano-banana"],
  fetchMode: "per_task",
  routes: [{method: "POST", path: "/vendor/images/:model", type: "submit", decode: "decode", render: "render"}],
};
export const native = {
  decode: function(ctx) { return {kind: "submit", model: ctx.params.model, requestBody: ctx.body.value}; },
  render: function(ctx, task) { return task; },
};
export function buildSubmitRequest() { return {}; }
export function parseSubmitResponse() { return {}; }
export function buildQueryRequest() { return {}; }
export function parseTaskResult() { return {}; }
`

func TestArtcraftModelsUseSiteModelConfiguration(t *testing.T) {
	db := newArtcraftTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Ability{}))
	require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "site-video-model", ChannelId: 1, Enabled: true}).Error)
	require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "site-image-model", ChannelId: 1, Enabled: true}).Error)
	require.NoError(t, db.Create(&model.Ability{Group: "default", Model: "disabled-model", ChannelId: 1, Enabled: false}).Error)
	require.NoError(t, db.Create(&model.Ability{Group: "other", Model: "other-group-model", ChannelId: 1, Enabled: true}).Error)
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	model.InitColumnsForTest()

	router := gin.New()
	router.GET("/v1/models", func(c *gin.Context) {
		c.Set("id", 7)
		c.Set("group", "default")
	}, ArtcraftModels)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/models", nil))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Models []string `json:"models"`
		Data   []string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, []string{"site-image-model", "site-video-model"}, resp.Models)
	assert.Equal(t, resp.Models, resp.Data)

}

func TestArtcraftGenerateResolvesConfiguredMapping(t *testing.T) {
	generation := jsplugin.DefaultRegistry.Generation()
	if _, exists := generation.Get("artcraft-test"); !exists {
		_, err := jsplugin.DefaultRegistry.Register(artcraftMappingPluginSource, jsplugin.Options{})
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, jsplugin.DefaultRegistry.Unregister("artcraft-test"))
		})
	}

	previousMappings, hadMappings := settingMappingOption()
	require.NoError(t, setting.SetArtcraftRouteMappingsForTest([]setting.ArtcraftRouteMapping{{
		InferencePath: "/v1/generate/image/multi_function/*",
		PluginKey:     "artcraft-test",
		RoutePath:     "/vendor/images/:model",
		Method:        "POST",
	}}))
	t.Cleanup(func() {
		restoreMappings(previousMappings, hadMappings)
	})

	mapping, ok := matchArtcraftRouteMapping("/v1/generate/image/multi_function/nano_banana")
	require.True(t, ok)
	pinned, params, err := resolveArtcraftPinnedRoute(mapping, "/v1/generate/image/multi_function/nano_banana")
	require.NoError(t, err)
	assert.Equal(t, "artcraft-test", pinned.Plugin.Meta.Key)
	assert.Equal(t, "/vendor/images/:model", pinned.Route.Path)
	assert.Equal(t, "nano-banana", params["model"])

	assert.Error(t, validateArtcraftMappingUnknownPlugin())
}

func validateArtcraftMappingUnknownPlugin() error {
	return ValidateArtcraftRouteMappings(`[{"inference_path":"/v1/generate/x","plugin_key":"missing-plugin","route_path":"/x","method":"POST"}]`)
}

func settingMappingOption() (string, bool) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	value, ok := common.OptionMap[setting.ArtcraftRouteMappingsKey]
	return value, ok
}

func restoreMappings(value string, existed bool) {
	common.OptionMapRWMutex.Lock()
	defer common.OptionMapRWMutex.Unlock()
	if existed {
		common.OptionMap[setting.ArtcraftRouteMappingsKey] = value
		return
	}
	delete(common.OptionMap, setting.ArtcraftRouteMappingsKey)
}

func newArtcraftTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	previousDB := model.DB
	dsn := "file:artcraft_" + strings.ReplaceAll(t.Name(), "/", "_") + "?mode=memory&cache=shared"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.ArtcraftJob{}, &model.ArtcraftMediaFile{}, &model.Task{}))
	model.DB = db
	t.Cleanup(func() {
		model.DB = previousDB
		if sqlDB, sqlErr := db.DB(); sqlErr == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}
