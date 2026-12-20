package model

import (
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const (
	ArtcraftJobStatusPending   = "pending"
	ArtcraftJobStatusStarted   = "started"
	ArtcraftJobStatusSucceeded = "complete_success"
	ArtcraftJobStatusFailed    = "complete_failure"
)

// ArtcraftJob stores a native task submitted through the Artcraft compatibility
// API. Media lives in ArtcraftMediaFile so /v1/media_files and /v1/jobs can
// share one source of truth.
type ArtcraftJob struct {
	Id            int    `json:"id" gorm:"primaryKey;autoIncrement"`
	JobToken      string `json:"job_token" gorm:"type:varchar(64);uniqueIndex"`
	UserId        int    `json:"user_id" gorm:"index"`
	InferencePath string `json:"inference_path" gorm:"type:varchar(255)"`
	Model         string `json:"model" gorm:"type:varchar(128);index"`
	Prompt        string `json:"prompt" gorm:"type:text"`
	InferenceText string `json:"inference_text" gorm:"type:text"`

	UpstreamTaskId string `json:"upstream_task_id" gorm:"type:varchar(128);index"`
	UpstreamBase   string `json:"upstream_base" gorm:"type:varchar(255)"`
	UpstreamKey    string `json:"upstream_key" gorm:"type:varchar(128)"`

	Status     string `json:"status" gorm:"type:varchar(32);index"`
	FailReason string `json:"fail_reason" gorm:"type:text"`

	PrimaryMediaToken string `json:"primary_media_token" gorm:"type:varchar(64)"`
	PrimaryMediaClass string `json:"primary_media_class" gorm:"type:varchar(32)"`
	BatchToken        string `json:"batch_token" gorm:"type:varchar(64)"`

	CreatedAt    int64 `json:"created_at" gorm:"bigint;index"`
	UpdatedAt    int64 `json:"updated_at" gorm:"bigint"`
	CompletedAt  int64 `json:"completed_at" gorm:"bigint"`
	LastPolledAt int64 `json:"last_polled_at" gorm:"bigint"`

	DeletedAt gorm.DeletedAt `json:"-" gorm:"index"`
}

// ArtcraftMediaFile is one media object returned by /v1/media_files.
type ArtcraftMediaFile struct {
	Id             int            `json:"id" gorm:"primaryKey;autoIncrement"`
	Token          string         `json:"token" gorm:"type:varchar(64);uniqueIndex"`
	UserId         int            `json:"user_id" gorm:"index"`
	BatchToken     string         `json:"batch_token" gorm:"type:varchar(64);index"`
	PromptToken    string         `json:"prompt_token" gorm:"type:varchar(64)"`
	Filename       string         `json:"filename" gorm:"type:varchar(255)"`
	MediaClass     string         `json:"media_class" gorm:"type:varchar(32);index"`
	MediaType      string         `json:"media_type" gorm:"type:varchar(64)"`
	OriginCategory string         `json:"origin_category" gorm:"type:varchar(32);index"`
	IsUserUpload   bool           `json:"is_user_upload" gorm:"index"`
	CDNUrl         string         `json:"cdn_url" gorm:"type:text"`
	ThumbnailUrl   string         `json:"thumbnail_url" gorm:"type:text"`
	DurationMs     int64          `json:"duration_ms" gorm:"bigint;default:0"`
	Model          string         `json:"model" gorm:"type:varchar(128)"`
	CreatedAt      int64          `json:"created_at" gorm:"bigint;index"`
	DeletedAt      gorm.DeletedAt `json:"-" gorm:"index"`
}

func (ArtcraftJob) TableName() string { return "artcraft_jobs" }

func (ArtcraftMediaFile) TableName() string { return "artcraft_media_files" }

func CreateArtcraftJob(job *ArtcraftJob) error {
	now := time.Now().Unix()
	if job.CreatedAt == 0 {
		job.CreatedAt = now
	}
	job.UpdatedAt = now
	return DB.Create(job).Error
}

func SaveArtcraftJob(job *ArtcraftJob) error {
	job.UpdatedAt = time.Now().Unix()
	return DB.Model(job).Select(
		"status", "fail_reason", "updated_at", "completed_at",
		"primary_media_token", "primary_media_class", "batch_token",
		"upstream_task_id", "last_polled_at",
	).Updates(job).Error
}

func GetArtcraftJobByToken(token string) (*ArtcraftJob, error) {
	var job ArtcraftJob
	err := DB.Where("job_token = ?", token).First(&job).Error
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// ListArtcraftJobsNeedingSync returns jobs that have an upstream task and have
// not reached a terminal state yet, so the Artcraft poller can mirror the
// native task status into the job row.
func ListArtcraftJobsNeedingSync(userId int, limit int) ([]ArtcraftJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var jobs []ArtcraftJob
	err := DB.Where("user_id = ?", userId).
		Where("upstream_task_id <> ?", "").
		Where("status IN ?", []string{ArtcraftJobStatusPending, ArtcraftJobStatusStarted}).
		Order("id").Limit(limit).Find(&jobs).Error
	return jobs, err
}

func ListArtcraftJobs(userId int, limit int, include []string) ([]ArtcraftJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	query := DB.Where("user_id = ?", userId)
	if len(include) > 0 {
		query = query.Where("status IN ?", include)
	}
	var jobs []ArtcraftJob
	err := query.Order("created_at desc").Limit(limit).Find(&jobs).Error
	return jobs, err
}

func CreateArtcraftMediaFile(file *ArtcraftMediaFile) error {
	if file.CreatedAt == 0 {
		file.CreatedAt = time.Now().Unix()
	}
	err := DB.Create(file).Error
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "duplicate") {
		return nil
	}
	return err
}

func GetArtcraftMediaFileByToken(token string) (*ArtcraftMediaFile, error) {
	var file ArtcraftMediaFile
	err := DB.Where("token = ?", token).First(&file).Error
	if err != nil {
		return nil, err
	}
	return &file, nil
}

func GetArtcraftMediaFilesByTokens(tokens []string) ([]ArtcraftMediaFile, error) {
	var files []ArtcraftMediaFile
	if len(tokens) == 0 {
		return files, nil
	}
	err := DB.Where("token IN ?", tokens).Find(&files).Error
	return files, err
}

func CountArtcraftMediaFiles(userId int) (int64, error) {
	var count int64
	err := DB.Model(&ArtcraftMediaFile{}).Where("user_id = ?", userId).Count(&count).Error
	return count, err
}

// NewArtcraftToken returns a short opaque identifier for jobs and media.
func NewArtcraftToken(prefix string) string {
	return prefix + common.GetUUID()
}
