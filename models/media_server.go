package models

import "github.com/google/uuid"

// Media server types. The row is typed so another kind of server (Jellyfin) is a new
// client (modules.MediaServerClient) and a new value here, not a second table and page.
const (
	MediaServerTypePlex      = "plex"
	MediaServerTypeNavidrome = "navidrome"
)

// MediaServerSection is one part of a media server a library can be linked to, as the
// library form offers it: a Plex music section, or a Navidrome library.
type MediaServerSection struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Locations []string `json:"locations"`
}

// MediaServer is one media server Autotaggerr tells to refresh an album after its
// files' tags change. Zero, one or several may be configured, and each library names
// the ones that scan it (LibraryMediaServer) — two Plex servers sharing one share is
// two links, not two libraries. See docs/media-servers.md.
//
// It replaces the plex_base_url / plex_token keys in config.json, which made Plex one
// server for the whole process; database.MigrateLegacyPlex turns those into a row.
type MediaServer struct {
	Base
	Name    string `gorm:"uniqueIndex;not null" json:"name"`
	Type    string `gorm:"not null" json:"type"`
	Enabled bool   `json:"enabled"`
	BaseURL string `json:"base_url"`
	// WebURL is where a browser reaches this server, for links into it. Empty links
	// through app.plex.tv for Plex, which reaches the server from any browser signed in
	// to the account, and to BaseURL for Navidrome.
	WebURL string `json:"web_url"`
	// Username is the Navidrome user to log in as, with Token its password. Empty means
	// Token is an API key (Navidrome 0.65 and later). Plex has no use for it.
	Username string `json:"username"`
	// Token authenticates every request: the X-Plex-Token, or a Navidrome API key or
	// password. Write-only, like the other credentials: settable through the API, never
	// returned.
	Token string `json:"-"`
}

// LibraryMediaServer says a media server scans a library, and in which of its
// sections (for Navidrome, its libraries). An empty SectionKey searches every music section on that server: the
// album a refresh goes to is the one the server lists the file in, so a wider search
// costs requests, never a wrong album. Naming the section only saves those requests.
type LibraryMediaServer struct {
	LibraryID     uuid.UUID `gorm:"type:uuid;primaryKey" json:"library_id"`
	MediaServerID uuid.UUID `gorm:"type:uuid;primaryKey;index" json:"media_server_id"`
	SectionKey    string    `json:"section_key"`
}
