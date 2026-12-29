package routers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/aunefyren/autotaggerr/auth"
	"github.com/aunefyren/autotaggerr/collection"
	"github.com/aunefyren/autotaggerr/components"
	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// idParam parses the :id path parameter as a UUID, writing a 400 on failure.
func (a *API) idParam(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid id"})
		return uuid.Nil, false
	}
	return id, true
}

// getEntity fetches one row of T by :id. Shared by all typed get handlers.
func getEntity[T any](a *API, c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var row T
	if err := a.DB.First(&row, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	c.JSON(http.StatusOK, row)
}

// deleteEntity deletes one row of T by :id. Shared by all typed delete handlers.
func deleteEntity[T any](a *API, c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var row T
	res := a.DB.Where("id = ?", id).Delete(&row)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "delete failed"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	c.Status(http.StatusNoContent)
}

// --- Data sources -----------------------------------------------------------

// validDataSourceType lists the providers the app knows how to talk to. Kept as
// one function so the create and update paths cannot drift apart.
func validDataSourceType(t string) bool {
	switch t {
	case models.DataSourceTypeMusicBrainz,
		models.DataSourceTypeAcoustID,
		models.DataSourceTypeCoverArtArchive,
		models.DataSourceTypeFanart:
		return true
	}
	return false
}

type dataSourceInput struct {
	Name      *string  `json:"name"`
	Type      *string  `json:"type"`
	BaseURL   *string  `json:"base_url"`
	Contact   *string  `json:"contact"`
	RateLimit *float64 `json:"rate_limit"`
	Enabled   *bool    `json:"enabled"`
	// APIKey is write-only: settable here, never returned (json:"-" on the model).
	APIKey *string `json:"api_key"`
}

func (in dataSourceInput) apply(ds *models.DataSource) {
	if in.Name != nil {
		ds.Name = *in.Name
	}
	if in.Type != nil {
		ds.Type = *in.Type
	}
	if in.BaseURL != nil {
		ds.BaseURL = *in.BaseURL
	}
	if in.Contact != nil {
		ds.Contact = *in.Contact
	}
	if in.RateLimit != nil {
		ds.RateLimit = *in.RateLimit
	}
	if in.Enabled != nil {
		ds.Enabled = *in.Enabled
	}
	if in.APIKey != nil {
		ds.APIKey = *in.APIKey
	}
}

func (a *API) getDataSource(c *gin.Context) { getEntity[models.DataSource](a, c) }

// rateLimitProblem refuses a rate on a source whose pace is fixed in code. Only the
// MusicBrainz client reads a row's rate_limit; on any other type it was stored and
// ignored, so a caller setting it would believe it had done something.
func (in dataSourceInput) rateLimitProblem(dsType string) string {
	if in.RateLimit == nil || dsType == models.DataSourceTypeMusicBrainz {
		return ""
	}
	return fmt.Sprintf("rate_limit applies only to MusicBrainz sources — %s requests are paced by the app at %g/s", dsType, fixedRateLimit(dsType))
}

// deleteDataSource re-applies the MusicBrainz source afterwards: deleting the mirror
// in use has to send the next request somewhere that still exists.
func (a *API) deleteDataSource(c *gin.Context) {
	deleteEntity[models.DataSource](a, c)
	if c.Writer.Status() == http.StatusNoContent {
		components.ApplyMusicBrainzSource(a.DB)
	}
}

func (a *API) createDataSource(c *gin.Context) {
	var in dataSourceInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.Name == nil || *in.Name == "" || in.Type == nil || *in.Type == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name and type are required"})
		return
	}
	if !validDataSourceType(*in.Type) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported data source type"})
		return
	}
	if problem := in.rateLimitProblem(*in.Type); problem != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": problem})
		return
	}
	// One AcoustID, one Cover Art Archive, one fanart.tv. A second row of a singleton
	// type is never used — only the first is looked up — so it is rejected here rather
	// than accepted and silently ignored.
	if models.DataSourceIsSingleton(*in.Type) {
		var existing int64
		if err := a.DB.Model(&models.DataSource{}).Where("type = ?", *in.Type).Count(&existing).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "create failed"})
			return
		}
		if existing > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "a " + *in.Type + " source already exists — edit that one instead"})
			return
		}
	}

	ds := models.DataSource{Enabled: true}
	in.apply(&ds)
	if err := a.DB.Create(&ds).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create failed"})
		return
	}
	if ds.Type == models.DataSourceTypeMusicBrainz {
		components.ApplyMusicBrainzSource(a.DB)
	}
	c.JSON(http.StatusCreated, ds)
}

func (a *API) updateDataSource(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var ds models.DataSource
	if err := a.DB.First(&ds, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var in dataSourceInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.Type != nil && !validDataSourceType(*in.Type) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unsupported data source type"})
		return
	}
	dsType := ds.Type
	if in.Type != nil {
		dsType = *in.Type
	}
	if problem := in.rateLimitProblem(dsType); problem != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": problem})
		return
	}
	in.apply(&ds)
	if err := a.DB.Save(&ds).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update failed"})
		return
	}
	// Artwork lookups remember "no image for this MBID" for a day. Those answers
	// were recorded under the old settings — most likely before this source had a
	// key at all — so keeping them would make a freshly configured provider look
	// broken until tomorrow.
	if ds.Type == models.DataSourceTypeFanart || ds.Type == models.DataSourceTypeCoverArtArchive {
		modules.ResetArtworkNegativeCache()
	}
	// The client holds the URL, contact and rate in memory. Applied for any
	// MusicBrainz row, not only the one in use: enabling or disabling one can change
	// which row that is.
	if ds.Type == models.DataSourceTypeMusicBrainz {
		components.ApplyMusicBrainzSource(a.DB)
	}
	c.JSON(http.StatusOK, ds)
}

// --- Managers ---------------------------------------------------------------

type managerInput struct {
	Name               *string `json:"name"`
	Type               *string `json:"type"`
	Enabled            *bool   `json:"enabled"`
	LidarrBaseURL      *string `json:"lidarr_base_url"`
	LidarrAPIKey       *string `json:"lidarr_api_key"`
	LidarrHeaderCookie *string `json:"lidarr_header_cookie"`
	LidarrWebURL       *string `json:"lidarr_web_url"`
	// Pointer like every other field here: absent means "leave it alone", which is
	// what lets the UI PATCH one setting without resending the API key.
	LidarrSkipArtistRefresh *bool `json:"lidarr_skip_artist_refresh"`
	// Clearable for the same reason as a library's references: null is "back to the
	// default", and a plain pointer could not tell it from "not sent".
	DefaultDataSourceID clearableUUID `json:"default_data_source_id"`
}

func (in managerInput) apply(m *models.Manager) {
	if in.Name != nil {
		m.Name = *in.Name
	}
	if in.Type != nil {
		m.Type = *in.Type
	}
	if in.Enabled != nil {
		m.Enabled = *in.Enabled
	}
	if in.LidarrBaseURL != nil {
		m.LidarrBaseURL = *in.LidarrBaseURL
	}
	if in.LidarrAPIKey != nil {
		m.LidarrAPIKey = *in.LidarrAPIKey
	}
	if in.LidarrHeaderCookie != nil {
		m.LidarrHeaderCookie = *in.LidarrHeaderCookie
	}
	if in.LidarrWebURL != nil {
		m.LidarrWebURL = strings.TrimSpace(*in.LidarrWebURL)
	}
	if in.LidarrSkipArtistRefresh != nil {
		m.LidarrSkipArtistRefresh = *in.LidarrSkipArtistRefresh
	}
	if in.DefaultDataSourceID.Set {
		m.DefaultDataSourceID = in.DefaultDataSourceID.Value
	}
}

func validManagerType(t string) bool {
	return t == models.ManagerTypeLidarr || t == models.ManagerTypeAutotaggerr
}

func (a *API) getManager(c *gin.Context) { getEntity[models.Manager](a, c) }

// testManager probes one manager's connection on demand, with the credentials the
// pipeline itself would use — it builds the manager through components.NewManager, the
// same constructor a scan calls, rather than re-deriving a client from config.
//
// A rejected probe is still a successful test, so the status is 200 either way and the
// verdict is in the body; a non-2xx would make the UI report "the test failed" for the
// case where the test worked perfectly and the answer was no. The two `*_set` flags are
// there because the most confusing failure is not a wrong credential but an absent one:
// they say what was sent without ever returning the secret.
func (a *API) testManager(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var m models.Manager
	if err := a.DB.First(&m, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	manager, err := components.NewManager(m)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	healthy, probeErr := manager.HealthCheck()
	out := gin.H{
		"healthy":     healthy,
		"api_key_set": m.LidarrAPIKey != "",
		"cookie_set":  m.LidarrHeaderCookie != "",
	}
	if probeErr != nil {
		out["error"] = probeErr.Error()
		logger.Log.Warnf("manager %q failed its connection test: %s", m.Name, probeErr.Error())
	}
	// Reachable is not the same as compatible: say so here, where the user is looking
	// at the manager's settings, as well as on the health check.
	if advisor, ok := manager.(components.Advisor); ok && healthy {
		if warning, err := advisor.Advice(); err == nil && warning != "" {
			out["warning"] = warning
		}
	}
	c.JSON(http.StatusOK, out)
}

// deleteManager removes a manager, but first hands the artists it governs back to
// Autotaggerr rather than letting them fall to "managed by an authority that no longer
// exists".
//
// The detach is not a courtesy: the manager's selections are stored as desire rows it
// owns, and once its row is gone nothing can reconcile them — SyncLidarr returns early
// with no managers configured, deliberately, because a reconcile that cannot tell
// "unmonitored" from "gone" would delete those decisions instead of keeping them. So
// deleting is the last moment at which the information is still there to keep. See
// collection.DetachManagerArtists, which also explains why nothing happens to a Manager
// row that ends up governing nothing.
func (a *API) deleteManager(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	// Best-effort and logged, not fatal: a manager the user asked to delete must still
	// delete. The cost of failing here is stranded provenance, not lost files.
	if detached, err := collection.DetachManagerArtists(a.DB, id); err != nil {
		logger.Log.Warnf("failed to detach artists from manager %s before deleting it: %s", id, err.Error())
	} else if detached > 0 {
		logger.Log.Infof("detached %d artist(s) from manager %s before deleting it", detached, id)
	}
	deleteEntity[models.Manager](a, c)
}

func (a *API) createManager(c *gin.Context) {
	var in managerInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.Name == nil || *in.Name == "" || in.Type == nil || !validManagerType(*in.Type) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name and a valid type (lidarr|autotaggerr) are required"})
		return
	}
	m := models.Manager{Enabled: true}
	in.apply(&m)
	if err := a.DB.Create(&m).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create failed"})
		return
	}
	c.JSON(http.StatusCreated, m)
}

func (a *API) updateManager(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var m models.Manager
	if err := a.DB.First(&m, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var in managerInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.Type != nil && !validManagerType(*in.Type) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid manager type"})
		return
	}
	in.apply(&m)
	// The history cursor is the Lidarr follower's, not the form's: Save writes back the
	// row as loaded, and a follower pass between the load and this save would be
	// rewound (process.Runner.FollowLidarr).
	if err := a.DB.Omit("lidarr_history_cursor").Save(&m).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update failed"})
		return
	}
	c.JSON(http.StatusOK, m)
}

// --- Tagger profiles --------------------------------------------------------

type taggerProfileInput struct {
	Name                               *string `json:"name"`
	WriteTags                          *bool   `json:"write_tags"`
	RemoveValues                       *bool   `json:"remove_values"`
	UseCurrentArtistName               *bool   `json:"use_current_artist_name"`
	UseCustomArtistDelimiter           *bool   `json:"use_custom_artist_delimiter"`
	CustomArtistDelimiter              *string `json:"custom_artist_delimiter"`
	CustomArtistDelimiterCommas        *bool   `json:"custom_artist_delimiter_commas"`
	IgnoreRedundantContributingArtists *bool   `json:"ignore_redundant_contributing_artists"`
	MaxGenres                          *int    `json:"max_genres"`
	MP3MultiValueTags                  *bool   `json:"mp3_multi_value_tags"`
	SingleRecordLabel                  *bool   `json:"single_record_label"`
	MusicBrainzReleaseType             *bool   `json:"musicbrainz_release_type"`
	IgnoreRemixEditions                *bool   `json:"ignore_remix_editions"`
	OriginalDateAsDate                 *bool   `json:"original_date_as_date"`
	FullAlbumArtist                    *bool   `json:"full_album_artist"`
	ArtistSortLists                    *bool   `json:"artist_sort_lists"`
	ReleaseComment                     *bool   `json:"release_comment"`
	NamingArtistFolder                 *string `json:"naming_artist_folder"`
	NamingAlbumFolder                  *string `json:"naming_album_folder"`
	NamingMediaFolder                  *string `json:"naming_media_folder"`
	NamingTrackFile                    *string `json:"naming_track_file"`
	NamingArtistFolderConflict         *string `json:"naming_artist_folder_conflict"`
	NamingAlbumFolderConflict          *string `json:"naming_album_folder_conflict"`
}

func (in taggerProfileInput) apply(p *models.TaggerProfile) {
	if in.Name != nil {
		p.Name = *in.Name
	}
	if in.WriteTags != nil {
		p.WriteTags = *in.WriteTags
	}
	if in.RemoveValues != nil {
		p.RemoveValues = *in.RemoveValues
	}
	if in.UseCurrentArtistName != nil {
		p.UseCurrentArtistName = *in.UseCurrentArtistName
	}
	if in.UseCustomArtistDelimiter != nil {
		p.UseCustomArtistDelimiter = *in.UseCustomArtistDelimiter
	}
	if in.CustomArtistDelimiter != nil {
		p.CustomArtistDelimiter = *in.CustomArtistDelimiter
	}
	if in.CustomArtistDelimiterCommas != nil {
		p.CustomArtistDelimiterCommas = *in.CustomArtistDelimiterCommas
	}
	if in.IgnoreRedundantContributingArtists != nil {
		p.IgnoreRedundantContributingArtists = *in.IgnoreRedundantContributingArtists
	}
	if in.MaxGenres != nil {
		p.MaxGenres = *in.MaxGenres
	}
	if in.MP3MultiValueTags != nil {
		p.MP3MultiValueTags = *in.MP3MultiValueTags
	}
	if in.SingleRecordLabel != nil {
		p.SingleRecordLabel = *in.SingleRecordLabel
	}
	if in.MusicBrainzReleaseType != nil {
		p.MusicBrainzReleaseType = *in.MusicBrainzReleaseType
	}
	if in.IgnoreRemixEditions != nil {
		p.IgnoreRemixEditions = *in.IgnoreRemixEditions
	}
	if in.OriginalDateAsDate != nil {
		p.OriginalDateAsDate = *in.OriginalDateAsDate
	}
	if in.FullAlbumArtist != nil {
		p.FullAlbumArtist = *in.FullAlbumArtist
	}
	if in.ArtistSortLists != nil {
		p.ArtistSortLists = *in.ArtistSortLists
	}
	if in.ReleaseComment != nil {
		p.ReleaseComment = *in.ReleaseComment
	}
	if in.NamingArtistFolder != nil {
		p.NamingArtistFolder = strings.TrimSpace(*in.NamingArtistFolder)
	}
	if in.NamingAlbumFolder != nil {
		p.NamingAlbumFolder = strings.TrimSpace(*in.NamingAlbumFolder)
	}
	if in.NamingMediaFolder != nil {
		p.NamingMediaFolder = strings.TrimSpace(*in.NamingMediaFolder)
	}
	if in.NamingTrackFile != nil {
		p.NamingTrackFile = strings.TrimSpace(*in.NamingTrackFile)
	}
	if in.NamingArtistFolderConflict != nil {
		p.NamingArtistFolderConflict = strings.TrimSpace(*in.NamingArtistFolderConflict)
	}
	if in.NamingAlbumFolderConflict != nil {
		p.NamingAlbumFolderConflict = strings.TrimSpace(*in.NamingAlbumFolderConflict)
	}
}

// checkProfileNaming rejects a profile whose naming templates would render a layout
// the rest of the app cannot read back (modules.ValidateNamingTemplates). Warnings do
// not block a save; the profile editor shows them from the preview.
func checkProfileNaming(c *gin.Context, p models.TaggerProfile) bool {
	check := modules.ValidateNamingTemplates(p.Naming())
	if check.OK() {
		return true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": check.Err().Error(), "naming": check})
	return false
}

func (a *API) getTaggerProfile(c *gin.Context) { getEntity[models.TaggerProfile](a, c) }

// deleteTaggerProfile refuses (409) a profile a library is tagged by, and the last
// profile there is. Either would leave a library naming no profile, and a library
// without one used to be tagged by whichever profile sorted first.
func (a *API) deleteTaggerProfile(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var exists int64
	if err := a.DB.Model(&models.TaggerProfile{}).Where("id = ?", id).Count(&exists).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "delete failed"})
		return
	}
	if exists == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var users []string
	if err := a.DB.Model(&models.Library{}).Where("tagger_profile_id = ?", id).Order("name").Pluck("name", &users).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "delete failed"})
		return
	}
	if len(users) > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "this profile tags " + strings.Join(users, ", ") + " — give them another profile first"})
		return
	}
	var count int64
	if err := a.DB.Model(&models.TaggerProfile{}).Count(&count).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "delete failed"})
		return
	}
	if count == 1 {
		c.JSON(http.StatusConflict, gin.H{"error": "the last tagger profile cannot be deleted — every library needs one"})
		return
	}
	deleteEntity[models.TaggerProfile](a, c)
}

func (a *API) createTaggerProfile(c *gin.Context) {
	var in taggerProfileInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.Name == nil || *in.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name is required"})
		return
	}
	p := models.TaggerProfile{WriteTags: true}
	in.apply(&p)
	if !checkProfileNaming(c, p) {
		return
	}
	if err := a.DB.Create(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create failed"})
		return
	}
	c.JSON(http.StatusCreated, p)
}

func (a *API) updateTaggerProfile(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var p models.TaggerProfile
	if err := a.DB.First(&p, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var in taggerProfileInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	in.apply(&p)
	if !checkProfileNaming(c, p) {
		return
	}
	if err := a.DB.Save(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update failed"})
		return
	}
	c.JSON(http.StatusOK, p)
}

// --- Naming -----------------------------------------------------------------

// namingInfo is what the profile editor needs before anyone types: the defaults an
// empty template means, and every token with the template it may first appear in.
func (a *API) namingInfo(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"defaults": models.DefaultNamingTemplates(),
		"tokens":   modules.NamingTokens(),
	})
}

type namingPreviewSample struct {
	Label string `json:"label"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

// namingPreview renders unsaved templates against the built-in sample releases and
// validates them, so the editor shows what a save would accept — and what it would
// put where — through the same renderer the save and a move use. It answers 200 for
// templates that would be rejected: an invalid template is a successful preview.
func (a *API) namingPreview(c *gin.Context) {
	var in models.NamingTemplates
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	templates := models.NamingTemplates{
		ArtistFolder: strings.TrimSpace(in.ArtistFolder),
		AlbumFolder:  strings.TrimSpace(in.AlbumFolder),
		MediaFolder:  strings.TrimSpace(in.MediaFolder),
		TrackFile:    strings.TrimSpace(in.TrackFile),

		ArtistFolderConflict: strings.TrimSpace(in.ArtistFolderConflict),
		AlbumFolderConflict:  strings.TrimSpace(in.AlbumFolderConflict),
	}
	check := modules.ValidateNamingTemplates(templates)
	samples := []namingPreviewSample{}
	for _, sample := range modules.NamingSamples() {
		out := namingPreviewSample{Label: sample.Label}
		if path, err := modules.RenderLibraryPath(templates, sample.Release, sample.TrackID, sample.File); err != nil {
			out.Error = err.Error()
		} else {
			out.Path = filepath.ToSlash(path.Rel())
		}
		samples = append(samples, out)
	}
	// The conflict templates, each rendered with its own level's folder taken: what the
	// second of two editions, or of two same-named artists, would be named.
	conflicts := []namingPreviewSample{}
	if templates.ArtistFolderConflict != "" || templates.AlbumFolderConflict != "" {
		for _, sample := range modules.NamingConflictSamples() {
			out := namingPreviewSample{Label: sample.Label}
			if path, err := modules.RenderLibraryPathIn(templates, sample.Release, sample.TrackID, sample.File, sample.Taken); err != nil {
				out.Error = err.Error()
			} else {
				out.Path = filepath.ToSlash(path.Rel())
			}
			conflicts = append(conflicts, out)
		}
	}
	c.JSON(http.StatusOK, gin.H{"check": check, "samples": samples, "conflict_samples": conflicts})
}

// --- Libraries --------------------------------------------------------------

type libraryInput struct {
	Name             *string       `json:"name"`
	Path             *string       `json:"path"`
	ManagerID        clearableUUID `json:"manager_id"`
	DataSourceID     clearableUUID `json:"data_source_id"`
	TaggerProfileID  clearableUUID `json:"tagger_profile_id"`
	QualityProfileID clearableUUID `json:"quality_profile_id"`
	Enabled          *bool         `json:"enabled"`
	Cron             *string       `json:"cron"`
	UseAcoustID      *bool         `json:"use_acoustid"`
	AnalyseTempo     *bool         `json:"analyse_tempo"`
	BPMWrite         *string       `json:"bpm_write"`
	BPMMinConfidence *float64      `json:"bpm_min_confidence"`
	AnalyseLoudness  *bool         `json:"analyse_loudness"`
	ReplayGainWrite  *string       `json:"replaygain_write"`
	// MediaServers replaces the library's media server links as a set when present;
	// absent leaves them alone, an empty list removes them all.
	MediaServers *[]libraryMediaServerInput `json:"media_servers"`
}

// libraryMediaServerInput links a library to one media server, in one of its
// sections ("" for every music section).
type libraryMediaServerInput struct {
	MediaServerID uuid.UUID `json:"media_server_id"`
	SectionKey    string    `json:"section_key"`
}

// validate rejects a BPM setting the writers would not understand. The mode is an
// enum the UI offers as a select, and the confidence is a share — anything outside
// 0–1 is a mistake rather than a stricter or looser floor.
func (in libraryInput) validate() string {
	if in.ReplayGainWrite != nil && !models.ValidBPMWrite(*in.ReplayGainWrite) {
		return "replaygain_write must be one of \"\", \"" + models.BPMWriteFillEmpty + "\" or \"" + models.BPMWriteOverwrite + "\""
	}
	if in.BPMWrite != nil && !models.ValidBPMWrite(*in.BPMWrite) {
		return "bpm_write must be one of \"\", \"" + models.BPMWriteFillEmpty + "\" or \"" + models.BPMWriteOverwrite + "\""
	}
	if in.BPMMinConfidence != nil && (*in.BPMMinConfidence < 0 || *in.BPMMinConfidence > 1) {
		return "bpm_min_confidence must be between 0 and 1"
	}
	return ""
}

func (in libraryInput) apply(l *models.Library) {
	if in.Name != nil {
		l.Name = *in.Name
	}
	if in.Path != nil {
		l.Path = *in.Path
	}
	if in.ManagerID.Set {
		l.ManagerID = in.ManagerID.Value
	}
	if in.DataSourceID.Set {
		l.DataSourceID = in.DataSourceID.Value
	}
	if in.TaggerProfileID.Set {
		l.TaggerProfileID = in.TaggerProfileID.Value
	}
	if in.QualityProfileID.Set {
		l.QualityProfileID = in.QualityProfileID.Value
	}
	if in.Enabled != nil {
		l.Enabled = *in.Enabled
	}
	if in.Cron != nil {
		l.Cron = *in.Cron
	}
	if in.UseAcoustID != nil {
		l.UseAcoustID = *in.UseAcoustID
	}
	if in.AnalyseTempo != nil {
		l.AnalyseTempo = *in.AnalyseTempo
	}
	if in.AnalyseLoudness != nil {
		l.AnalyseLoudness = *in.AnalyseLoudness
	}
	if in.ReplayGainWrite != nil {
		l.ReplayGainWrite = *in.ReplayGainWrite
	}
	if in.BPMWrite != nil {
		l.BPMWrite = *in.BPMWrite
	}
	if in.BPMMinConfidence != nil {
		l.BPMMinConfidence = *in.BPMMinConfidence
	}
}

// checkLibraryMediaServers validates the links an edit asks for: each server must
// exist, and appear once — a library is in one section of a server, or in all of them.
// Writes a 400 and reports false, like checkLibraryDataSource.
func (a *API) checkLibraryMediaServers(c *gin.Context, links *[]libraryMediaServerInput) bool {
	if links == nil {
		return true
	}
	seen := map[uuid.UUID]bool{}
	for _, link := range *links {
		if seen[link.MediaServerID] {
			c.JSON(http.StatusBadRequest, gin.H{"error": "a media server can be linked to a library once"})
			return false
		}
		seen[link.MediaServerID] = true
		var count int64
		a.DB.Model(&models.MediaServer{}).Where("id = ?", link.MediaServerID).Count(&count)
		if count == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "media server not found"})
			return false
		}
	}
	return true
}

// replaceLibraryMediaServers makes a library's links exactly the given set. nil keeps
// what is there.
func replaceLibraryMediaServers(tx *gorm.DB, libraryID uuid.UUID, links *[]libraryMediaServerInput) error {
	if links == nil {
		return nil
	}
	if err := tx.Where("library_id = ?", libraryID).Delete(&models.LibraryMediaServer{}).Error; err != nil {
		return err
	}
	for _, link := range *links {
		row := models.LibraryMediaServer{LibraryID: libraryID, MediaServerID: link.MediaServerID, SectionKey: strings.TrimSpace(link.SectionKey)}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}

// loadLibraryView reads a library with its media server links, as every library
// endpoint returns it. The links are never null, so the form can range over them.
func loadLibraryView(db *gorm.DB, id uuid.UUID) (models.Library, error) {
	var l models.Library
	if err := db.Preload("MediaServers").First(&l, "id = ?", id).Error; err != nil {
		return l, err
	}
	if l.MediaServers == nil {
		l.MediaServers = []models.LibraryMediaServer{}
	}
	return l, nil
}

// clearableUUID is an optional reference that can also be cleared: absent leaves the
// field alone, null clears it, a UUID sets it. A plain *uuid.UUID cannot tell absent
// from null, and for these references the difference is the setting itself — "no
// manager" and "back to the default" are choices, and an edit making one was silently
// ignored. Every optional reference an edit form can reset goes through this.
type clearableUUID struct {
	Set   bool
	Value *uuid.UUID
}

func (c *clearableUUID) UnmarshalJSON(b []byte) error {
	c.Set = true
	if string(b) == "null" {
		c.Value = nil
		return nil
	}
	var id uuid.UUID
	if err := json.Unmarshal(b, &id); err != nil {
		return err
	}
	c.Value = &id
	return nil
}

func (a *API) getLibrary(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	l, err := loadLibraryView(a.DB, id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	c.JSON(http.StatusOK, l)
}

// deleteLibrary removes a library with its media server links. Nothing on disk or on
// the servers changes.
func (a *API) deleteLibrary(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var deleted int64
	err := a.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("library_id = ?", id).Delete(&models.LibraryMediaServer{}).Error; err != nil {
			return err
		}
		res := tx.Where("id = ?", id).Delete(&models.Library{})
		deleted = res.RowsAffected
		return res.Error
	})
	switch {
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "delete failed"})
	case deleted == 0:
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	default:
		c.Status(http.StatusNoContent)
	}
}

// checkLibraryDataSource validates a library's chosen data source: it must exist and
// must be a *metadata* provider. Assigning AcoustID or an artwork provider here was
// accepted before and then quietly ignored by the pipeline, because
// `resolveManagerRow`/tagging only ever want release metadata. Writing a 400 and
// reporting false keeps the handler bodies flat.
func (a *API) checkLibraryDataSource(c *gin.Context, id *uuid.UUID) bool {
	if id == nil {
		return true // unset means "use the default", which is always allowed
	}

	var ds models.DataSource
	if err := a.DB.First(&ds, "id = ?", *id).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "data source not found"})
		return false
	}
	if models.DataSourceCategory(ds.Type) != models.DataSourceCategoryMetadata {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": "a library's data source must be a metadata provider, not " + ds.Type,
		})
		return false
	}
	return true
}

// checkLibraryTaggerProfile validates a library's profile when an edit names one: it
// must exist, and it cannot be cleared. There is no "default" profile to fall back
// to — a library says which profile tags it (database.pinFallbackTaggerProfile).
// Absent leaves the library's own alone.
func (a *API) checkLibraryTaggerProfile(c *gin.Context, ref clearableUUID) bool {
	if !ref.Set {
		return true
	}
	if ref.Value == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a library needs a tagger profile"})
		return false
	}
	var count int64
	a.DB.Model(&models.TaggerProfile{}).Where("id = ?", *ref.Value).Count(&count)
	if count == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "tagger profile not found"})
		return false
	}
	return true
}

func (a *API) createLibrary(c *gin.Context) {
	var in libraryInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if in.Name == nil || *in.Name == "" || in.Path == nil || *in.Path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name and path are required"})
		return
	}
	if problem := in.validate(); problem != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": problem})
		return
	}
	if !a.checkLibraryDataSource(c, in.DataSourceID.Value) || !a.checkLibraryMediaServers(c, in.MediaServers) {
		return
	}
	// A create that names no profile gets the first, the one the seed made: a caller
	// that has never heard of profiles (an older client, a script) still gets a
	// library that says what it is tagged by.
	if !in.TaggerProfileID.Set || in.TaggerProfileID.Value == nil {
		var first models.TaggerProfile
		if err := a.DB.Order("id").First(&first).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "create a tagger profile first — every library needs one"})
			return
		}
		in.TaggerProfileID = clearableUUID{Set: true, Value: &first.ID}
	}
	if !a.checkLibraryTaggerProfile(c, in.TaggerProfileID) || !a.checkLibraryQualityProfile(c, in.QualityProfileID, in.ManagerID.Value) {
		return
	}
	l := models.Library{Enabled: true}
	in.apply(&l)
	if err := a.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&l).Error; err != nil {
			return err
		}
		return replaceLibraryMediaServers(tx, l.ID, in.MediaServers)
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create failed"})
		return
	}
	l, _ = loadLibraryView(a.DB, l.ID)
	c.JSON(http.StatusCreated, l)
}

func (a *API) updateLibrary(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var l models.Library
	if err := a.DB.First(&l, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var in libraryInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	if problem := in.validate(); problem != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": problem})
		return
	}
	if !a.checkLibraryDataSource(c, in.DataSourceID.Value) || !a.checkLibraryMediaServers(c, in.MediaServers) ||
		!a.checkLibraryTaggerProfile(c, in.TaggerProfileID) {
		return
	}
	managerAfter := l.ManagerID
	if in.ManagerID.Set {
		managerAfter = in.ManagerID.Value
	}
	if !a.checkLibraryQualityProfile(c, in.QualityProfileID, managerAfter) {
		return
	}
	wasEnabled := l.Enabled
	in.apply(&l)
	if err := a.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Omit(clause.Associations).Save(&l).Error; err != nil {
			return err
		}
		return replaceLibraryMediaServers(tx, l.ID, in.MediaServers)
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update failed"})
		return
	}
	// The collection counts only enabled libraries' files (models.InEnabledLibrary),
	// so switching one changes what it owns: re-derive it rather than leave the
	// library's albums standing until the next scan.
	if l.Enabled != wasEnabled {
		a.Rebuilder.Request()
	}
	l, _ = loadLibraryView(a.DB, l.ID)
	c.JSON(http.StatusOK, l)
}

// --- Auth providers ---------------------------------------------------------

type authProviderInput struct {
	Name         *string `json:"name"`
	Type         *string `json:"type"`
	Enabled      *bool   `json:"enabled"`
	Issuer       *string `json:"issuer"`
	ClientID     *string `json:"client_id"`
	ClientSecret *string `json:"client_secret"`
	Scopes       *string `json:"scopes"`
	RedirectURL  *string `json:"redirect_url"`
	AllowSignup  *bool   `json:"allow_signup"`
	DefaultRole  *string `json:"default_role"`
}

func (in authProviderInput) apply(p *models.AuthProvider) {
	if in.Name != nil {
		p.Name = *in.Name
	}
	if in.Type != nil {
		p.Type = *in.Type
	}
	if in.Enabled != nil {
		p.Enabled = *in.Enabled
	}
	if in.Issuer != nil {
		p.Issuer = strings.TrimSuffix(strings.TrimSpace(*in.Issuer), "/")
	}
	if in.ClientID != nil {
		p.ClientID = *in.ClientID
	}
	// Omitting client_secret keeps the stored one, so the UI can edit a provider
	// without ever receiving (or resending) the secret.
	if in.ClientSecret != nil {
		p.ClientSecret = *in.ClientSecret
	}
	if in.Scopes != nil {
		p.Scopes = *in.Scopes
	}
	if in.RedirectURL != nil {
		p.RedirectURL = *in.RedirectURL
	}
	if in.AllowSignup != nil {
		p.AllowSignup = *in.AllowSignup
	}
	if in.DefaultRole != nil {
		p.DefaultRole = *in.DefaultRole
	}
}

func (a *API) getAuthProvider(c *gin.Context) { getEntity[models.AuthProvider](a, c) }

func (a *API) deleteAuthProvider(c *gin.Context) {
	deleteEntity[models.AuthProvider](a, c)
	auth.ResetProviderCache()
}

func (a *API) listAuthProviders(c *gin.Context) {
	var rows []models.AuthProvider
	if err := a.DB.Order("name").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list auth providers"})
		return
	}
	// ClientSecret is hidden via json:"-" on the model.
	c.JSON(http.StatusOK, rows)
}

func (a *API) createAuthProvider(c *gin.Context) {
	var in authProviderInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	p := models.AuthProvider{Type: models.AuthProviderTypeOIDC, Enabled: true, DefaultRole: models.UserRoleAdmin}
	in.apply(&p)
	if err := validateAuthProvider(p); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := a.DB.Create(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "create failed"})
		return
	}
	auth.ResetProviderCache()
	c.JSON(http.StatusCreated, p)
}

func (a *API) updateAuthProvider(c *gin.Context) {
	id, ok := a.idParam(c)
	if !ok {
		return
	}
	var p models.AuthProvider
	if err := a.DB.First(&p, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var in authProviderInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body"})
		return
	}
	in.apply(&p)
	if err := validateAuthProvider(p); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := a.DB.Save(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "update failed"})
		return
	}
	auth.ResetProviderCache()
	c.JSON(http.StatusOK, p)
}

// validateAuthProvider rejects configurations that cannot possibly complete a
// login, so the failure surfaces at save time rather than as a broken login button.
func validateAuthProvider(p models.AuthProvider) error {
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("name is required")
	}
	if p.Type != models.AuthProviderTypeOIDC {
		return errors.New("type must be oidc")
	}
	if strings.TrimSpace(p.ClientID) == "" || strings.TrimSpace(p.ClientSecret) == "" {
		return errors.New("client_id and client_secret are required")
	}
	u, err := url.Parse(strings.TrimSpace(p.Issuer))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("issuer must be an absolute URL, e.g. https://id.example.com/application/o/autotaggerr")
	}
	if u.Scheme != "https" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
		return errors.New("issuer must use https")
	}
	return nil
}
