package router

import (
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/gin-gonic/gin"
)

// ArtcraftTaskDispatch runs this site's ordinary task relay in process: the
// built-in task adaptor selects a channel by the requested model's configured
// channels and submits through the task plugin its channel uses.
func ArtcraftTaskDispatch(c *gin.Context) {
	middleware.TokenAuth()(c)
	if c.IsAborted() {
		return
	}
	middleware.Distribute()(c)
	if c.IsAborted() {
		return
	}
	controller.RelayTask(c)
}

// SetArtcraftRouter serves the Artcraft desktop client's backend contract on
// top of New API. Each route authenticates with the normal dashboard
// credential (access token for media/session, token or access token for
// generation).
func SetArtcraftRouter(router *gin.Engine) {
	v1 := router.Group("/v1")
	v1.Use(middleware.RouteTag("relay"))

	// Session and model discovery.
	v1.GET("/session", controller.ArtcraftUserAuth(), controller.ArtcraftSession)
	// new-api's own top-up discovery hides every payment method until the
	// administrator confirms payment compliance; Artcraft's pricing modal needs
	// the gateway toggles, so expose an ungated copy for the desktop client.
	v1.GET("/topup/info", controller.ArtcraftUserAuth(), controller.ArtcraftTopUpInfo)
	// GET /v1/models is already registered by SetRelayRouter for API keys; that
	// handler forwards dashboard-credential requests to ArtcraftModels.

	// Media library. The Rust client also uploads images/videos and deletes
	// files through `/v1/media_files/file/:token` and `/upload/*`.
	media := v1.Group("/media_files")
	media.Use(middleware.DisableCache())
	{
		media.GET("/file/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaFileGet)
		media.GET("/content/:token", controller.ArtcraftMediaFileServe)
		media.DELETE("/file/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaDelete)
		media.GET("/batch", controller.ArtcraftUserAuth(), controller.ArtcraftMediaFileBatch)
		media.GET("/list", controller.ArtcraftUserAuth(), controller.ArtcraftMediaList)
		media.GET("/list/user/:username", controller.ArtcraftUserAuth(), controller.ArtcraftMediaListUser)
		media.GET("/search_session", controller.ArtcraftUserAuth(), controller.ArtcraftMediaSearchSession)
		media.GET("/mesh/list", controller.ArtcraftUserAuth(), controller.ArtcraftMediaListByClass("mesh"))
		media.GET("/splat/list", controller.ArtcraftUserAuth(), controller.ArtcraftMediaListByClass("splat"))
		media.GET("/by_job/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaListByJob)
		media.POST("/upload", controller.ArtcraftUserAuth(), controller.ArtcraftMediaUploadMultipart)
		media.POST("/upload/image", controller.ArtcraftUserAuth(), controller.ArtcraftMediaUploadImage)
		media.POST("/upload/new_video", controller.ArtcraftUserAuth(), controller.ArtcraftMediaUploadVideo)
		media.POST("/upload/new_engine_asset", controller.ArtcraftUserAuth(), controller.ArtcraftMediaUploadMultipart)
		media.POST("/upload/project/*path", controller.ArtcraftUserAuth(), controller.ArtcraftMediaUploadProject)
		media.POST("/upload/url", controller.ArtcraftUserAuth(), controller.ArtcraftMediaUploadUploadURL)
		media.POST("/rename/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaRename)
		media.POST("/cover_image/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaCoverImage)
		media.POST("/visibility/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaVisibility)
		media.DELETE("/delete/:token", controller.ArtcraftUserAuth(), controller.ArtcraftMediaDelete)
	}

	// Jobs.
	jobs := v1.Group("/jobs")
	jobs.Use(middleware.DisableCache())
	{
		jobs.GET("/session", controller.ArtcraftUserAuth(), controller.ArtcraftJobsListSession)
		jobs.GET("/batch", controller.ArtcraftUserAuth(), controller.ArtcraftJobsBatch)
		jobs.GET("/job/:token", controller.ArtcraftUserAuth(), controller.ArtcraftJobGet)
		jobs.DELETE("/job/:token", controller.ArtcraftUserAuth(), controller.ArtcraftJobDelete)
	}

	// Generation contract. Requests are dispatched to the plugin task router
	// in-process, so the model must be served by a task-plugin channel.
	generate := v1.Group("/generate")
	generate.POST("/*path", controller.ArtcraftUserAuth(), controller.ArtcraftGenerate)
}
