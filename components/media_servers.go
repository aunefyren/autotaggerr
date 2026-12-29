package components

import (
	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"gorm.io/gorm"
)

// MediaServersForLibrary is the media servers a library is refreshed on: its links to
// enabled servers, each client narrowed to the linked section. Read from the rows on
// every call, the way BuildForLibrary reads the manager — so a server added, edited or
// linked takes effect on the next run, not the next restart. A nil db, a library with
// no links, and a failed read all give no servers: a refresh is a follow-up to a write
// that already happened, never a reason for one to fail.
func MediaServersForLibrary(db *gorm.DB, library models.Library) modules.MediaServerTargets {
	if db == nil {
		return nil
	}
	var links []models.LibraryMediaServer
	if err := db.Where("library_id = ?", library.ID).Find(&links).Error; err != nil {
		logger.Log.Warnf("failed to read the media servers of library %q: %s", library.Name, err.Error())
		return nil
	}
	if len(links) == 0 {
		return nil
	}
	servers := MediaServerClients(db)
	var out modules.MediaServerTargets
	for _, link := range links {
		if server, ok := servers[link.MediaServerID.String()]; ok {
			out = append(out, server.ForSection(link.SectionKey))
		}
	}
	return out
}

// MediaServerClients is a client per enabled media server, by row ID — what a refresh
// flush needs to send each queued album to the server it came from.
func MediaServerClients(db *gorm.DB) map[string]modules.MediaServerClient {
	out := map[string]modules.MediaServerClient{}
	if db == nil {
		return out
	}
	var rows []models.MediaServer
	if err := db.Where("enabled = ?", true).Order("name").Find(&rows).Error; err != nil {
		logger.Log.Warnf("failed to read the media servers: %s", err.Error())
		return out
	}
	for _, row := range rows {
		client, err := modules.NewMediaServer(row)
		if err != nil {
			logger.Log.Warnf("skipping media server %q: %s", row.Name, err.Error())
			continue
		}
		out[row.ID.String()] = client
	}
	return out
}

// PlexServerClients is the enabled Plex servers alone, by row ID, for what only Plex
// has: accounts and play history.
func PlexServerClients(db *gorm.DB) map[string]*modules.PlexClient {
	out := map[string]*modules.PlexClient{}
	for id, client := range MediaServerClients(db) {
		if plex, ok := client.(*modules.PlexClient); ok {
			out[id] = plex
		}
	}
	return out
}
