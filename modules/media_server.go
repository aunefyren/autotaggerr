package modules

import (
	"errors"
	"fmt"

	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/models"
)

// MediaServerClient is one media server Autotaggerr talks to: PlexClient or
// NavidromeClient. Built from its row per use (NewMediaServer). See
// docs/media-servers.md.
type MediaServerClient interface {
	// Kind is the row's type (models.MediaServerType*), RowID its ID.
	Kind() string
	RowID() string
	DisplayName() string
	// ForSection narrows the client to one section (a Plex library section, a Navidrome
	// library); empty is all of them.
	ForSection(sectionKey string) MediaServerClient
	MusicSections() ([]models.MediaServerSection, error)
	// HealthCheck proves the credentials can do what a refresh does.
	HealthCheck() (bool, error)
	// AlbumKey is what RefreshAlbums needs to refresh the album holding a file, or ""
	// when there is nothing to refresh. The key means nothing on another server.
	AlbumKey(q AlbumQuery) (string, error)
	// RefreshAlbums asks for these albums to be re-read, and answers one error (or nil)
	// per key, in order.
	RefreshAlbums(keys []string) []error
	// AlbumLink is where a browser finds the album, or "" when the server lacks it.
	AlbumLink(q AlbumQuery) (string, error)
	// ScanSections asks the server to look for new and moved files.
	ScanSections() error
	// RefreshScans says RefreshAlbums is itself such a scan, so asking for one straight
	// after it would only repeat it.
	RefreshScans() bool
}

// MediaServerTargets are the media servers one library is refreshed on, each narrowed
// to the library's section on it. Empty — nil included — refreshes nothing. Built per
// library from its links (components.MediaServersForLibrary).
type MediaServerTargets []MediaServerClient

// AlbumQuery is what is known about an album when a server is asked for it: one of its
// files, and the names and release it was tagged with. Each server uses what it can.
type AlbumQuery struct {
	FilePath, RootDir string
	ReleaseID         string
	AlbumTitle        string
	// ArtistNames are the names the album may be filed under (AlbumArtistNames).
	ArtistNames []string
	TrackTitle  string
}

// NewMediaServer builds the client for a media server row.
func NewMediaServer(row models.MediaServer) (MediaServerClient, error) {
	switch row.Type {
	case models.MediaServerTypePlex:
		return NewPlexServer(row), nil
	case models.MediaServerTypeNavidrome:
		return NewNavidromeServer(row), nil
	}
	return nil, fmt.Errorf("unknown media server type %q", row.Type)
}

// AlbumQueryForItem is the query for an indexed file, read from its cached release the
// way the tagging path derives it, under the library's own tagger settings. False when
// the release is not cached: then there is nothing to search by, and the caller has no
// link rather than a wrong one.
func AlbumQueryForItem(filePath, rootDir string, correlation models.Correlation, tagger models.TaggerSettings) (AlbumQuery, bool) {
	release, cached := CachedRelease(correlation.MBReleaseID)
	if !cached || len(release.ArtistCredit) == 0 {
		return AlbumQuery{}, false
	}
	track, _, found := matchCorrelatedTrack(release, correlation)
	if !found {
		return AlbumQuery{}, false
	}
	return albumQuery(filePath, rootDir, release, track, tagger), true
}

func albumQuery(filePath, rootDir string, release models.MusicBrainzReleaseResponse, track models.Track, tagger models.TaggerSettings) AlbumQuery {
	return AlbumQuery{
		FilePath: filePath, RootDir: rootDir, ReleaseID: release.ID, AlbumTitle: release.Title,
		ArtistNames: AlbumArtistNames(release, tagger), TrackTitle: track.Title,
	}
}

// QueueAlbumRefresh queues a refresh of the album holding a file whose tags changed. An
// error is not fatal: the tags are written, and only the refresh is lost.
func QueueAlbumRefresh(refreshSet *AlbumRefreshSet, server MediaServerClient, q AlbumQuery) error {
	key, err := server.AlbumKey(q)
	if err != nil {
		return fmt.Errorf("find album %q: %w", q.AlbumTitle, err)
	}
	if key == "" {
		logger.Log.Debugf("no album on %s holds %s; nothing to refresh", server.DisplayName(), q.FilePath)
		return nil
	}
	refreshSet.Add(server.RowID(), q.AlbumTitle, key)
	return nil
}

// ErrMediaServerGone is an album queued on a server that is no longer there to ask.
var ErrMediaServerGone = errors.New("the media server was removed or disabled before the refresh")

// SendAlbumRefreshes sends each queued album to the server it was queued on — one call
// per server, since a server may refresh them all with one request — and answers one
// error (or nil) per album, in order.
func SendAlbumRefreshes(albums []AlbumRefresh, servers map[string]MediaServerClient) []error {
	errs := make([]error, len(albums))
	byServer := map[string][]int{}
	var order []string
	for i, album := range albums {
		if servers[album.ServerID] == nil {
			errs[i] = ErrMediaServerGone
			continue
		}
		if byServer[album.ServerID] == nil {
			order = append(order, album.ServerID)
		}
		byServer[album.ServerID] = append(byServer[album.ServerID], i)
	}
	for _, id := range order {
		keys := make([]string, 0, len(byServer[id]))
		for _, i := range byServer[id] {
			keys = append(keys, albums[i].Key)
		}
		for n, err := range servers[id].RefreshAlbums(keys) {
			errs[byServer[id][n]] = err
		}
	}
	return errs
}
