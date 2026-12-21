package modules

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/aunefyren/autotaggerr/files"
	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/metadata"
	"github.com/aunefyren/autotaggerr/models"
)

// releaseSearchLimit bounds a manual-attach search page, and maxReleaseSearchLimit
// caps what a caller may ask for. A free-text search of a common album title
// returns hundreds of editions, so the fix for "I cannot find it" is a narrower
// query plus paging — not an unbounded list.
const (
	releaseSearchLimit    = 25
	maxReleaseSearchLimit = 100
)

// SearchMusicBrainzReleases runs a fielded release search. It is used by manual
// attach, where a human identifies a file MusicBrainz could not. Results are not
// cached: search queries are one-off and the picked release is fetched (and cached)
// separately by GetMusicBrainzRelease.
//
// The query/page types live in the metadata package so the MetadataSource port can
// name them without importing modules.
//
// A transient failure is retried once. Nothing stands in for a failed search — there
// is no cache to fall back to — so the alternative is telling someone who is in the
// middle of identifying a file to press the button again themselves.
func SearchMusicBrainzReleases(query metadata.ReleaseSearchQuery) (metadata.ReleaseSearchPage, error) {
	return retryTransient("release search", func() (metadata.ReleaseSearchPage, error) {
		return searchMusicBrainzReleasesOnce(query)
	})
}

func searchMusicBrainzReleasesOnce(query metadata.ReleaseSearchQuery) (metadata.ReleaseSearchPage, error) {
	if query.Empty() {
		return metadata.ReleaseSearchPage{}, nil
	}
	limit := query.Limit
	if limit <= 0 {
		limit = releaseSearchLimit
	}
	if limit > maxReleaseSearchLimit {
		limit = maxReleaseSearchLimit
	}
	offset := query.Offset
	if offset < 0 {
		offset = 0
	}

	lucene := query.Lucene()

	if err := RateLimit(); err != nil {
		return metadata.ReleaseSearchPage{}, err
	}

	endpoint := fmt.Sprintf("%s/release?query=%s&limit=%d&offset=%d&fmt=json",
		musicbrainzBaseURL(), url.QueryEscape(lucene), limit, offset)

	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return metadata.ReleaseSearchPage{}, err
	}
	req.Header.Set("User-Agent", musicbrainzUserAgent(files.ConfigFile.AutotaggerrVersion))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return metadata.ReleaseSearchPage{}, newTransientError(err, "MusicBrainz search failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet := readBodySnippet(resp.Body)
		if transientStatus(resp.StatusCode) {
			return metadata.ReleaseSearchPage{}, newTransientError(nil,
				"MusicBrainz unavailable for search %q (HTTP %d, retry later): %s", lucene, resp.StatusCode, snippet)
		}
		return metadata.ReleaseSearchPage{}, fmt.Errorf("MusicBrainz returned HTTP %d for search %q: %s",
			resp.StatusCode, lucene, snippet)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return metadata.ReleaseSearchPage{}, err
	}

	var parsed models.MusicBrainzReleaseSearchResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return metadata.ReleaseSearchPage{}, fmt.Errorf("failed to parse MusicBrainz search results: %w", err)
	}
	return metadata.ReleaseSearchPage{Count: parsed.Count, Offset: offset, Releases: parsed.Releases}, nil
}

// SearchResultFromRelease projects a full release onto the lean search-hit shape,
// so a release reached by pasting its MBID renders in the same list as a searched
// one instead of needing a second UI.
func SearchResultFromRelease(release models.MusicBrainzReleaseResponse) models.MusicBrainzReleaseSearchResult {
	hit := models.MusicBrainzReleaseSearchResult{
		ID:             release.ID,
		Title:          release.Title,
		Status:         release.Status,
		Date:           release.Date,
		Country:        release.Country,
		Disambiguation: release.Disambiguation,
		ArtistCredit:   release.ArtistCredit,
		Barcode:        release.Barcode,
	}
	for _, info := range release.LabelInfo {
		entry := models.MusicBrainzLabelInfo{CatalogNumber: info.CatalogNumber}
		if info.Label.Name != "" {
			entry.Label = &struct {
				Name string `json:"name"`
			}{Name: info.Label.Name}
		}
		hit.LabelInfo = append(hit.LabelInfo, entry)
	}
	hit.ReleaseGroup.ID = release.ReleaseGroup.ID
	hit.ReleaseGroup.Title = release.ReleaseGroup.Title
	hit.ReleaseGroup.PrimaryType = release.ReleaseGroup.PrimaryType
	for _, medium := range release.Media {
		count := medium.TrackCount
		if count == 0 {
			count = len(medium.Tracks)
		}
		hit.Media = append(hit.Media, struct {
			Format     string `json:"format"`
			TrackCount int    `json:"track-count"`
		}{Format: medium.Format, TrackCount: count})
	}
	return hit
}

// mbidPattern matches a bare MusicBrainz ID. Anchoring on the surrounding
// non-hex boundary lets it pull the ID out of a pasted musicbrainz.org URL.
var mbidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// ParsedMBID is an entity reference recognised in what the user typed.
type ParsedMBID struct {
	Entity string // "release", "release-group", "artist", "recording", or "" when unqualified
	MBID   string
}

// ParseMBIDInput recognises a bare MBID or a pasted musicbrainz.org URL. It is the
// escape hatch for a release that search cannot surface: MusicBrainz's own site is
// always a better search engine than a form, so let the user use it and paste the
// result back. Entity is empty for a bare MBID, where the caller decides what to
// try.
func ParseMBIDInput(input string) (ParsedMBID, bool) {
	input = strings.TrimSpace(input)
	if input == "" {
		return ParsedMBID{}, false
	}
	mbid := mbidPattern.FindString(input)
	if mbid == "" {
		return ParsedMBID{}, false
	}
	mbid = strings.ToLower(mbid)

	entity := ""
	for _, candidate := range []string{"release-group", "release", "artist", "recording"} {
		// Match the URL path segment, not a substring of the title: "/release/<id>".
		if strings.Contains(strings.ToLower(input), "/"+candidate+"/") {
			entity = candidate
			break
		}
	}
	return ParsedMBID{Entity: entity, MBID: mbid}, true
}

// ReleaseTrack is one selectable track of a release, flattened across media so the
// attach UI can show a single numbered list. RecordingID is carried because it —
// not the release-scoped track ID — is the identity that survives across releases.
type ReleaseTrack struct {
	TrackID     string `json:"track_id"`
	RecordingID string `json:"recording_id"`
	Title       string `json:"title"`
	Position    int    `json:"position"`
	Number      string `json:"number"`
	Medium      int    `json:"medium"`
	MediumTitle string `json:"medium_title"`
	Length      int    `json:"length"`
	// Video marks a track that is not audio (see models.Track.IsVideo). It is
	// carried rather than filtered out so the attach list can *show* the track and
	// label it: automatic mapping never proposes one, but a person ripping the audio
	// off a bonus DVD is choosing deliberately and must still be able to.
	Video bool `json:"video"`
}

// ReleaseTracks flattens a release's media into a single track list. It goes
// through GetMusicBrainzRelease, so a release already in the cache costs nothing.
//
// It is deliberately faithful — every track, video included. Filtering here would
// also silently narrow FindReleaseTrack, which validates a hand-picked track before
// it is attached, and turning a deliberate choice into "no such track" is the wrong
// way to express "we would not have suggested that".
func ReleaseTracks(release models.MusicBrainzReleaseResponse) []ReleaseTrack {
	var out []ReleaseTrack
	for _, medium := range release.Media {
		for _, track := range medium.Tracks {
			out = append(out, ReleaseTrack{
				TrackID:     track.ID,
				RecordingID: track.Recording.ID,
				Title:       track.Title,
				Position:    track.Position,
				Number:      track.Number,
				Medium:      medium.Position,
				MediumTitle: medium.Title,
				Length:      track.Length,
				Video:       track.IsVideo(),
			})
		}
	}
	return out
}

// FindReleaseTrack locates a track within a release by its release-scoped track ID.
// Manual attach validates the caller's choice against the real release rather than
// trusting the request body, so a typo cannot pin a file to a nonexistent track.
func FindReleaseTrack(release models.MusicBrainzReleaseResponse, trackID string) (ReleaseTrack, bool) {
	for _, t := range ReleaseTracks(release) {
		if t.TrackID == trackID {
			return t, true
		}
	}
	return ReleaseTrack{}, false
}

// artistSearchLimit bounds an artist search — again a human picking one result.
const artistSearchLimit = 25

// SearchMusicBrainzArtists runs a free-text artist search, used to add an artist to
// the collection before owning any of their files.
func SearchMusicBrainzArtists(query string) ([]models.MusicBrainzArtistSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}

	endpoint := fmt.Sprintf("%s/artist?query=%s&limit=%d&fmt=json",
		musicbrainzBaseURL(), url.QueryEscape(query), artistSearchLimit)

	var parsed models.MusicBrainzArtistSearchResponse
	if err := musicbrainzGetJSON(endpoint, &parsed); err != nil {
		return nil, err
	}
	return parsed.Artists, nil
}

// SearchMusicBrainzReleaseGroups searches albums by title (or any Lucene clause), so
// one can be wanted without first adding its artist. Like every search it is not
// cached; what is picked is read again through the cached editions browse.
func SearchMusicBrainzReleaseGroups(query string) ([]models.MusicBrainzReleaseGroupSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	endpoint := fmt.Sprintf("%s/release-group?query=%s&limit=%d&fmt=json",
		musicbrainzBaseURL(), url.QueryEscape(query), artistSearchLimit)

	var parsed models.MusicBrainzReleaseGroupSearchResponse
	if err := musicbrainzGetJSON(endpoint, &parsed); err != nil {
		return nil, err
	}
	return parsed.ReleaseGroups, nil
}

// SearchMusicBrainzRecordings searches songs. Each hit carries the releases it
// appears on, so a song can be wanted from any release or narrowed to some.
func SearchMusicBrainzRecordings(query string) ([]models.MusicBrainzRecordingSearchResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	endpoint := fmt.Sprintf("%s/recording?query=%s&limit=%d&fmt=json",
		musicbrainzBaseURL(), url.QueryEscape(query), artistSearchLimit)

	var parsed models.MusicBrainzRecordingSearchResponse
	if err := musicbrainzGetJSON(endpoint, &parsed); err != nil {
		return nil, err
	}
	return parsed.Recordings, nil
}

// releaseBrowseLimit bounds how many editions of one release-group are listed.
// Prolific groups (long-running reissue histories) can have dozens; this is enough
// to choose from without paging.
const releaseBrowseLimit = 100

// CachedReleaseGroupReleases is the edition list of a release-group as last fetched,
// fresh or stale, without asking MusicBrainz: for naming an edition on a page that
// lists many albums and must not make a request per row.
func CachedReleaseGroupReleases(releaseGroupID string) ([]models.MusicBrainzReleaseSearchResult, bool) {
	var editions []models.MusicBrainzReleaseSearchResult
	ok := mbCacheGetStale(models.MBEntityEditions, strings.TrimSpace(releaseGroupID), &editions)
	return editions, ok
}

// GetMusicBrainzReleaseGroupReleases lists every release (edition) of a
// release-group. This is the catalog side of "I want *this* specific release" —
// it browses MusicBrainz rather than reading what is owned on disk.
func GetMusicBrainzReleaseGroupReleases(releaseGroupID string) ([]models.MusicBrainzReleaseSearchResult, error) {
	releaseGroupID = strings.TrimSpace(releaseGroupID)
	if releaseGroupID == "" {
		return nil, nil
	}

	// Cached like the discography: the release-group page reads this on every open,
	// and an edition list changes about as often as a discography does.
	var fresh []models.MusicBrainzReleaseSearchResult
	if mbCacheGet(models.MBEntityEditions, releaseGroupID, &fresh) {
		return fresh, nil
	}

	var stale []models.MusicBrainzReleaseSearchResult
	ok := mbCacheGetStale(models.MBEntityEditions, releaseGroupID, &stale)

	// inc=media is required: browse (unlike search) omits format and track counts
	// without it, and those are exactly what distinguishes one edition from another.
	// inc=labels adds the label and catalog number, which a download's tags often
	// carry too; the barcode comes without asking.
	endpoint := fmt.Sprintf("%s/release?release-group=%s&inc=media+labels&limit=%d&fmt=json",
		musicbrainzBaseURL(), url.QueryEscape(releaseGroupID), releaseBrowseLimit)

	var parsed models.MusicBrainzReleaseBrowseResponse
	if err := musicbrainzGetJSON(endpoint, &parsed); err != nil {
		// A 404 here is the one error that says something about the release-group
		// rather than about the request, so it is checked before the stale fallback:
		// serving a cached edition list for a group that no longer exists is exactly
		// the state that kept these IDs being re-probed nightly forever.
		if notFoundStatus(HTTPStatus(err)) {
			if goneErr := confirmReleaseGroupGone(releaseGroupID, err); goneErr != nil {
				return nil, goneErr
			}
		}
		// Serve a stale list rather than an empty page when MusicBrainz is down.
		if ok {
			return stale, nil
		}
		return nil, err
	}

	mbCachePut(models.MBEntityEditions, releaseGroupID, parsed.Releases)
	return parsed.Releases, nil
}

// confirmReleaseGroupGone turns a 404 from the editions *browse* into a recorded
// deletion, but only after asking MusicBrainz about the release-group directly.
// Returns a GoneError when the group is confirmed absent, and nil when it is not —
// in which case the caller keeps treating the browse failure as an ordinary error.
//
// The second request is the whole point. `/release?release-group=X` answers 404 both
// when X does not exist and, in principle, for reasons that have nothing to do with X;
// a browse is a query, and a query returning nothing is not testimony about the filter.
// `/release-group/X` is testimony. One extra rate-limit slot per suspect buys the
// difference between retiring an album on evidence and retiring it on a guess, and it
// is spent once — the migration row is what stops the next pass asking again.
//
// A *merged* group cannot arrive here: MusicBrainz resolves merges internally and
// answers 200 with the survivor, so the old ID keeps working and there is no redirect
// to observe. Deletion is the only release-group migration this can detect.
func confirmReleaseGroupGone(releaseGroupID string, browseErr error) error {
	endpoint := fmt.Sprintf("%s/release-group/%s?fmt=json", musicbrainzBaseURL(), url.PathEscape(releaseGroupID))

	// Decoded into the discography shape rather than a bespoke one: the probe reads
	// nothing out of the payload, only whether there was a payload to read.
	var probe models.MusicBrainzArtistReleaseGroup
	err := musicbrainzGetJSON(endpoint, &probe)
	if err == nil {
		// The group is there; the browse 404 was about the browse. Nothing to record.
		logger.Log.Debugf("release-group %s browse returned 404 but the group resolves; not recording a deletion", releaseGroupID)
		return nil
	}
	if !notFoundStatus(HTTPStatus(err)) {
		// The confirmation itself failed for an unrelated reason — an outage, a
		// throttle. Silence is the correct output: recording a deletion off a failed
		// confirmation is the mistake this function exists to prevent.
		return nil
	}

	RecordDeletion(models.MigrationEntityReleaseGroup, releaseGroupID)
	return newGoneError(models.MigrationEntityReleaseGroup, releaseGroupID,
		HTTPStatus(browseErr), "release-group does not resolve on MusicBrainz")
}

// musicbrainzGetJSON performs a rate-limited, User-Agent'd GET and decodes JSON,
// retrying once if the request failed transiently. Factored out once a third call
// site appeared; the release fetch keeps its own version because it maps HTTP status
// codes to specific, actionable errors.
func musicbrainzGetJSON(endpoint string, out any) error {
	return retryTransientErr("request", func() error {
		return musicbrainzGetJSONOnce(endpoint, out)
	})
}

// musicbrainzGetJSONOnce is one attempt. Decoding into `out` on a retried attempt is
// safe because a failed attempt never reaches the decode — the transient cases all
// return before the body is read.
func musicbrainzGetJSONOnce(endpoint string, out any) error {
	if err := RateLimit(); err != nil {
		return err
	}

	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", musicbrainzUserAgent(files.ConfigFile.AutotaggerrVersion))

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return newTransientError(err, "MusicBrainz request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet := readBodySnippet(resp.Body)
		if transientStatus(resp.StatusCode) {
			return newTransientError(nil, "MusicBrainz unavailable (HTTP %d, retry later): %s", resp.StatusCode, snippet)
		}
		// Typed rather than formatted, so a caller that knows what its own 404 means
		// can upgrade it (see GetMusicBrainzReleaseGroupReleases). The message is
		// unchanged for everyone else — StatusError.Error renders what this used to.
		return &StatusError{Status: resp.StatusCode, Detail: snippet}
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("failed to parse MusicBrainz response: %w", err)
	}
	return nil
}
