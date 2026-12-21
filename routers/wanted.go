package routers

import (
	"net/http"
	"sort"

	"github.com/aunefyren/autotaggerr/collection"
	"github.com/aunefyren/autotaggerr/logger"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// wantedRow is one want that is not fully on disk, with the album and artist it
// belongs to: a row of the Collection page's Wanted tab and of the MCP list_wanted
// tool. The shortfall's own fields are inline.
type wantedRow struct {
	collection.Shortfall
	ArtistMBID       string `json:"artist_mb_id"`
	ArtistName       string `json:"artist_name"`
	ReleaseGroupMBID string `json:"release_group_mb_id"`
	Title            string `json:"title"`
	PrimaryType      string `json:"primary_type"`
	SecondaryTypes   string `json:"secondary_types"`
	FirstReleaseDate string `json:"first_release_date"`
	// Edition names the edition an edition or songs want is for, from what is
	// stored; absent for an album want, or an edition nothing stored names.
	Edition *collection.EditionLabel `json:"edition,omitempty"`
}

// wantedCollector gathers the rows while the collection list is computed. An album
// credited to several artists is judged once per artist there; it is one want, so it
// is listed once, under the first credited artist with something outstanding.
type wantedCollector struct {
	seen map[string]bool
	out  []wantedRow
}

func newWantedCollector() *wantedCollector {
	return &wantedCollector{seen: map[string]bool{}}
}

func (w *wantedCollector) add(rg models.CollectionReleaseGroup, artist models.CollectionArtist, view releaseGroupView) {
	if len(view.Outstanding) == 0 || w.seen[rg.MBID] {
		return
	}
	w.seen[rg.MBID] = true
	for _, s := range view.Outstanding {
		w.out = append(w.out, wantedRow{
			Shortfall:  s,
			ArtistMBID: artist.MBID, ArtistName: artist.Name,
			ReleaseGroupMBID: rg.MBID, Title: rg.Title,
			PrimaryType: rg.PrimaryType, SecondaryTypes: rg.SecondaryTypes,
			FirstReleaseDate: rg.FirstReleaseDate,
		})
	}
}

// rows names the editions and returns the rows, missing first, then by artist and
// album, so the list reads in a stable order before the client sorts it.
func (w *wantedCollector) rows(db *gorm.DB) []wantedRow {
	out := w.out
	if out == nil {
		return []wantedRow{}
	}
	refs := []collection.EditionRef{}
	for _, r := range out {
		if r.ReleaseMBID != "" {
			refs = append(refs, collection.EditionRef{ReleaseGroupMBID: r.ReleaseGroupMBID, ReleaseMBID: r.ReleaseMBID})
		}
	}
	labels, err := collection.EditionLabels(db, refs)
	if err != nil {
		logger.Log.Warnf("failed to name the wanted editions: %s", err.Error())
	}
	for i := range out {
		r := &out[i]
		if label, ok := labels[r.ReleaseMBID]; ok && r.ReleaseMBID != "" {
			label := label
			r.Edition = &label
			// An edition held of nothing has no track count of its own; the stored
			// edition list knows it.
			if r.Kind == collection.ShortfallKindEdition && r.TotalTracks == 0 {
				r.TotalTracks = label.TotalTracks
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.State == collection.ShortfallMissing) != (b.State == collection.ShortfallMissing) {
			return a.State == collection.ShortfallMissing
		}
		if a.ArtistName != b.ArtistName {
			return a.ArtistName < b.ArtistName
		}
		return a.Title < b.Title
	})
	return out
}

// listWanted is GET /wanted: every want not fully on disk, across the collection.
// ?library=<id> reads it in one library, like GET /artists: that library's wants and
// holdings, so an album wanted there and held only elsewhere is listed.
func (a *API) listWanted(c *gin.Context) {
	library, err := parseLibraryParam(c.Query("library"))
	if err != nil {
		respondErr(c, err)
		return
	}
	listing, err := a.collectionListing(library)
	if err != nil {
		respondErr(c, err)
		return
	}
	rows := listing.wanted
	if rows == nil {
		rows = []wantedRow{}
	}
	c.JSON(http.StatusOK, rows)
}
