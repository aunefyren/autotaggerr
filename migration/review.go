package migration

import (
	"fmt"
	"strings"

	"github.com/aunefyren/autotaggerr/collection"
	"github.com/aunefyren/autotaggerr/models"
	"github.com/aunefyren/autotaggerr/modules"
	"gorm.io/gorm"
)

// The review payload: what a pending migration actually means, in the words a person
// deciding on it needs.
//
// The stored row cannot answer that on its own. It holds two MBIDs, a kind and an
// impact snapshot, and for a release-group deletion — the commonest row by far on a
// manager-fed install — every one of those reads as a zero: no new ID (a deletion has
// none), no affected files (files are keyed by release, never by release-group), no
// affected desires in the ordinary case. Rendered literally that is "Album · ID does
// not resolve" with nothing under it, which states the symptom and answers none of the
// three questions the reader has: what is wrong, do I own this, and what happens if I
// press approve.
//
// So the answers are computed here, at read time, rather than stored. They depend on
// state that moves independently of the migration — files arrive, a manager stops
// listing an album, a repair is attempted — and a snapshot taken at detection would be
// confidently wrong by the time anybody looked at it.

// Review is a migration plus the context needed to decide on it.
//
// The structured fields are the contract; Problem and Effect are the same facts
// written out, so a client can render either without having to know the rules that
// distinguish a merge from a deletion or a retirable album from a blocked one.
type Review struct {
	models.MusicbrainzMigration

	// Source is the reporting source written the way it spells itself. Sent as its own
	// field rather than left for the client to map, so the page has no table of source
	// names to keep in step with the one in models.
	Source string `json:"source_label"`

	// ArtistMBID and ArtistName name the artist to act on. For a release-group row
	// this is the artist a manager refresh would target, which is the fix the
	// blocked case asks for — a bare album title does not tell the user where to go.
	ArtistMBID string `json:"artist_mb_id,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`

	// ArtistOpen is how many rows in the queue — this one included — are waiting on the
	// same artist. One manager refresh settles all of them, so a queue of eight albums
	// by one artist is one decision rather than eight, and a page that does not say so
	// invites the user to press approve seven more times.
	//
	// Counted across the whole queue, not the page: siblings sitting on page two are
	// exactly the ones a per-page count would hide.
	ArtistOpen int `json:"artist_open,omitempty"`

	// TargetArtistMBID and TargetReleaseGroupMBID place the entity a merge or re-key
	// moved to, when the collection holds it — what *"a manager re-keyed it"* or
	// *"merged into"* is about, as somewhere to go rather than an ID to copy. Empty when
	// the target is not in the collection (a deletion has none at all).
	TargetArtistMBID       string `json:"target_artist_mb_id,omitempty"`
	TargetReleaseGroupMBID string `json:"target_release_group_mb_id,omitempty"`

	// FilesOnDisk is how many indexed files sit under this entity. It is *not*
	// AffectedFiles: a retirement rewrites no file at all, and the honest answer to
	// "do I have files for this?" is a different number from "how many files would
	// this rewrite". Conflating them is what made a release-group row report zero
	// while the album was sitting on disk.
	FilesOnDisk int `json:"files_on_disk"`
	// Editions is the owned-edition rows under a release-group, so "12 files across
	// 2 editions" is sayable.
	Editions int `json:"editions,omitempty"`

	// AlbumMBID and AlbumTitle place a release row's edition in its album — "an
	// edition" with no album is not something anybody can recognise, and a deleted
	// release's own MusicBrainz page is the 404 that raised the row. AlbumInCollection
	// says the album has a page here to link to.
	AlbumMBID         string `json:"album_mb_id,omitempty"`
	AlbumTitle        string `json:"album_title,omitempty"`
	AlbumInCollection bool   `json:"album_in_collection,omitempty"`

	// OwnedEdition, Wants and CatalogSelected are what still refers to a deleted
	// release besides its files: the edition row approving drops, wants pinned to
	// that edition (left alone), and a manager's chosen edition. Read live, so the
	// effect sentence states what approving touches today rather than at detection.
	OwnedEdition    bool `json:"owned_edition,omitempty"`
	Wants           int  `json:"wants,omitempty"`
	CatalogSelected bool `json:"catalog_selected,omitempty"`

	// Owned and InCatalog are the two authorities that can object to a retirement:
	// files on disk, and a manager still listing the album.
	Owned     bool `json:"owned"`
	InCatalog bool `json:"in_catalog"`

	// Blocker is why approving would not complete right now, empty when nothing
	// objects. It is the same sentence the apply path would fail with, read before
	// the fact instead of after.
	Blocker string `json:"blocker,omitempty"`

	// NeedsManagerRefresh marks the one blocker that is not final: the manager still
	// lists the album, which a refresh of that artist may well change. It is what
	// tells the UI that approve will ask the manager rather than apply.
	NeedsManagerRefresh bool `json:"needs_manager_refresh"`

	// Problem is what is wrong, and Effect is what approving does about it — both
	// plain sentences, both safe to show verbatim.
	Problem string `json:"problem"`
	Effect  string `json:"effect"`
}

// Reviews decorates a list of migrations for the review UI.
//
// The sibling counts are filled in afterwards, from one grouped query over the whole
// queue rather than one query per row: the count is about rows this page may not
// contain, and asking per row would be the same query fifty times.
func Reviews(db *gorm.DB, rows []models.MusicbrainzMigration) []Review {
	out := make([]Review, 0, len(rows))
	for _, row := range rows {
		out = append(out, NewReview(db, row))
	}
	fillArtistOpen(db, out)
	return out
}

// fillArtistOpen counts the open album rows waiting on each artist.
//
// Album rows only. They are the ones a single manager refresh settles together, which
// is the fact the count exists to state; a release merge and an artist merge that
// happen to share an artist are two unrelated decisions and saying "2 waiting" about
// them would be a coincidence dressed as a reason.
func fillArtistOpen(db *gorm.DB, reviews []Review) {
	if db == nil || len(reviews) == 0 {
		return
	}

	type row struct {
		ArtistMBID string
		N          int
	}
	var counts []row
	err := db.Model(&models.CollectionReleaseGroup{}).
		Select("collection_release_groups.artist_mb_id as artist_mb_id, count(*) as n").
		Joins("JOIN musicbrainz_migrations ON musicbrainz_migrations.old_mb_id = collection_release_groups.mb_id").
		Where("musicbrainz_migrations.entity_type = ?", models.MigrationEntityReleaseGroup).
		Where("musicbrainz_migrations.status IN ?",
			[]string{models.MigrationStatusPending, models.MigrationStatusFailed}).
		Group("collection_release_groups.artist_mb_id").
		Scan(&counts).Error
	if err != nil {
		// A missing count costs a sentence on a row. It must not cost the row.
		return
	}

	byArtist := make(map[string]int, len(counts))
	for _, c := range counts {
		byArtist[c.ArtistMBID] = c.N
	}
	for i := range reviews {
		if reviews[i].EntityType != models.MigrationEntityReleaseGroup {
			continue
		}
		reviews[i].ArtistOpen = byArtist[reviews[i].ArtistMBID]
	}
}

// NewReview computes the review context for one migration.
//
// Every lookup here is best-effort: a missing collection row means the entity is
// already gone, which is information rather than an error, and a review that failed
// to render because one count could not be read would be worse than one that renders
// with the count absent.
func NewReview(db *gorm.DB, m models.MusicbrainzMigration) Review {
	r := Review{MusicbrainzMigration: m, Source: m.SourceLabel()}
	if db == nil {
		if m.EntityType == models.MigrationEntityRelease {
			// The detection snapshot is all there is without a database.
			r.FilesOnDisk = m.AffectedFiles
		}
		r.Problem, r.Effect = r.sentences()
		return r
	}

	switch m.EntityType {
	case models.MigrationEntityReleaseGroup:
		r.fillReleaseGroup(db)
	case models.MigrationEntityArtist:
		r.ArtistMBID = m.OldMBID
		r.ArtistName = m.Name
		r.FilesOnDisk = filesUnderArtist(db, m.OldMBID)
	default:
		r.FilesOnDisk = m.AffectedFiles
		var release models.CollectionRelease
		if err := db.Where("mb_id = ?", m.OldMBID).First(&release).Error; err == nil {
			r.ArtistMBID = release.ArtistMBID
			r.ArtistName = artistName(db, release.ArtistMBID)
			r.OwnedEdition = true
			r.AlbumMBID = release.ReleaseGroupMBID
			if r.Name == "" {
				r.Name = release.Title
			}
		}
		if m.Kind == models.MigrationKindDeleted {
			r.fillDeletedRelease(db)
		}
	}

	r.fillTarget(db)
	r.Problem, r.Effect = r.sentences()
	return r
}

// fillDeletedRelease names a release MusicBrainz no longer has and reads what still
// refers to it.
//
// The name comes from the release's last cached payload when the collection has no
// row for it: rows recorded before deletions were named at detection carry none, and
// the payload outlives the row until the deletion is applied. The file count is
// re-read rather than taken from the snapshot, for the reason FilesOnDisk gives.
func (r *Review) fillDeletedRelease(db *gorm.DB) {
	if summary, ok := modules.CachedReleaseSummary(r.OldMBID); ok {
		if r.Name == "" {
			r.Name = summary.Title
		}
		if r.AlbumMBID == "" {
			r.AlbumMBID = summary.ReleaseGroupMBID
		}
		r.AlbumTitle = summary.ReleaseGroupName
		if r.ArtistMBID == "" {
			// Linked only when the collection holds the artist: the link is a collection
			// page, and the credit alone still names them.
			if name := artistName(db, summary.ArtistMBID); name != "" {
				r.ArtistMBID, r.ArtistName = summary.ArtistMBID, name
			} else {
				r.ArtistName = summary.ArtistName
			}
		}
	}
	if r.ArtistMBID == "" && r.SubjectArtistMBID != "" {
		r.ArtistMBID = r.SubjectArtistMBID
		r.ArtistName = artistName(db, r.SubjectArtistMBID)
	}
	if r.AlbumMBID != "" {
		var rg models.CollectionReleaseGroup
		if err := db.Where("mb_id = ?", r.AlbumMBID).First(&rg).Error; err == nil {
			r.AlbumInCollection = true
			if r.AlbumTitle == "" {
				r.AlbumTitle = rg.Title
			}
			if r.ArtistMBID == "" {
				r.ArtistMBID = rg.ArtistMBID
				r.ArtistName = artistName(db, rg.ArtistMBID)
			}
		}
	}

	r.FilesOnDisk = countRows(db, &models.LibraryItem{}, "mb_release_id = ?", r.OldMBID)
	r.Wants = countRows(db, &models.CollectionDesire{}, "release_mb_id = ?", r.OldMBID)
	r.CatalogSelected = countRows(db, &models.CollectionReleaseGroup{}, "catalog_release_mb_id = ?", r.OldMBID) > 0
}

// fillTarget places the surviving entity of a merge or re-key in the collection.
func (r *Review) fillTarget(db *gorm.DB) {
	if r.NewMBID == "" {
		return
	}
	switch r.EntityType {
	case models.MigrationEntityArtist:
		if countRows(db, &models.CollectionArtist{}, "mb_id = ?", r.NewMBID) > 0 {
			r.TargetArtistMBID = r.NewMBID
		}
	case models.MigrationEntityReleaseGroup:
		var rg models.CollectionReleaseGroup
		if err := db.Where("mb_id = ?", r.NewMBID).First(&rg).Error; err == nil {
			r.TargetArtistMBID, r.TargetReleaseGroupMBID = rg.ArtistMBID, rg.MBID
		}
	default:
		var release models.CollectionRelease
		if err := db.Where("mb_id = ?", r.NewMBID).First(&release).Error; err == nil {
			r.TargetArtistMBID, r.TargetReleaseGroupMBID = release.ArtistMBID, release.ReleaseGroupMBID
		}
	}
}

// fillReleaseGroup reads the album's own row plus the blocker that decides what
// approving will do.
func (r *Review) fillReleaseGroup(db *gorm.DB) {
	var rg models.CollectionReleaseGroup
	if err := db.Where("mb_id = ?", r.OldMBID).First(&rg).Error; err != nil {
		// Already retired, by an earlier approval or an artist prune. Nothing objects
		// to a retirement that has happened, so the row is left with no blocker — which
		// is the truth — but still names the artist when the drain remembered one.
		if r.SubjectArtistMBID != "" {
			r.ArtistMBID = r.SubjectArtistMBID
			r.ArtistName = artistName(db, r.SubjectArtistMBID)
		}
		return
	}

	r.ArtistMBID = rg.ArtistMBID
	r.ArtistName = artistName(db, rg.ArtistMBID)
	r.Owned = rg.Owned
	r.InCatalog = rg.InCatalog
	r.Editions = countRows(db, &models.CollectionRelease{}, "release_group_mb_id = ?", r.OldMBID)
	r.FilesOnDisk = filesUnderReleaseGroup(db, r.OldMBID)

	// Asked of collection rather than re-derived, for the same reason the apply path
	// asks: two implementations of "may this be retired" would eventually disagree,
	// and the one shown to the user would be the wrong one to trust.
	check := collection.ReleaseGroupRetirable
	if r.Kind == models.MigrationKindRedirect {
		check = collection.ReleaseGroupRetirableAfterRekey
	}
	retirable, reason, err := check(db, r.OldMBID)
	if err != nil {
		return
	}
	if !retirable {
		r.Blocker = reason
		// Only the catalog objection is repairable. Files on disk and an authored want
		// are objections a manager refresh cannot answer, and `in_catalog` with no
		// Lidarr to ask is not an objection at all (collection.LidarrCanList).
		r.NeedsManagerRefresh = reason == collection.CatalogClaim
		if r.NeedsManagerRefresh {
			r.holdForRefreshSetting(db)
		}
	}
}

// holdForRefreshSetting turns a repairable row into a stuck one when nobody can be
// asked: every Lidarr manager governing the artist has artist refresh turned off, so
// the repair pass would skip them all and the press would do nothing. The row then names the setting as its
// blocker, the way every other blocker names its cause. The hold itself is right — the
// manager is the authority, and it still lists the album.
func (r *Review) holdForRefreshSetting(db *gorm.DB) {
	off, err := collection.RefreshTurnedOff(db, r.ArtistMBID)
	if err != nil || len(off) == 0 {
		return
	}
	r.NeedsManagerRefresh = false
	r.Blocker = fmt.Sprintf("the manager still lists this album, and artist refresh is "+
		"turned off for %s, so it cannot be asked to re-read the artist — turn it on "+
		"under Managers, or refresh the artist in Lidarr yourself", quoteNames(off))
}

// quoteNames lists manager names for a sentence: "A", "A" and "B", "A", "B" and "C".
func quoteNames(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
}

// sentences writes Problem and Effect for this migration.
//
// One switch rather than sentences scattered through the fill functions, so the
// wording of the four cases can be read against each other — they are the whole
// user-facing surface of this feature.
func (r Review) sentences() (problem, effect string) {
	files := plural(r.FilesOnDisk, "file", "files")
	// The source is named rather than assumed. Every one of these sentences is a report
	// of what one data source said about one identifier, and there is nothing about a
	// merged identity that is particular to MusicBrainz — so the sentence takes the name
	// from the row and reads correctly the day a second source reports one.
	source := r.SourceLabel()

	switch {
	case r.EntityType == models.MigrationEntityReleaseGroup && r.Kind == models.MigrationKindRedirect:
		problem = source + " moved this album to another ID. The old ID still names a real " +
			"album, so nothing flagged it — the old row would stay beside the new one, with " +
			"no catalog entry and any want you had for it stranded there."
		if r.SourceType() == models.MigrationSourceManual {
			problem = "Marked by hand as the same album as the one under the new ID: a " +
				"leftover row from a re-key the manager made without the sync pairing them."
		}
		problem += " " + r.diskSentence()
		switch {
		case r.Blocker != "" && r.Owned:
			effect = "Approving would not remove anything yet: files on disk still resolve to " +
				"the old album. The next processing run re-reads them from the manager, and " +
				"this is retried after it."
		case r.Blocker != "":
			effect = "Approving would not remove anything right now: " + r.Blocker + "."
		default:
			effect = "Approving moves your wants to the new ID and removes the old row from " +
				"your collection view. No files are touched."
		}
		return problem, effect

	case r.EntityType == models.MigrationEntityReleaseGroup:
		problem = source + " does not have this album under the ID Autotaggerr holds. " +
			"That is usually a manager holding an ID its metadata service has since " +
			"dropped or re-keyed, rather than the album being gone — so the ID is " +
			"checked with the manager before anything is removed."
		problem += " " + r.diskSentence()

		switch {
		case r.NeedsManagerRefresh:
			who := "the manager"
			if r.ArtistName != "" {
				who = fmt.Sprintf("the manager to re-read %s", r.ArtistName)
			}
			effect = fmt.Sprintf("Approving asks %s. If the album is mis-keyed the manager "+
				"corrects the ID and this entry resolves itself; if the manager stops "+
				"listing the album, it is removed from your collection. No files are "+
				"touched and nothing is deleted from the manager either way.", who)
		case r.Blocker != "":
			effect = "Approving would not remove anything right now: " + r.Blocker + "."
		default:
			effect = "Approving removes the album from your collection view. " +
				"No files are touched, and nothing is deleted from the manager."
		}
		return problem, effect

	case r.Kind == models.MigrationKindDeleted && r.EntityType == models.MigrationEntityArtist:
		problem = source + " no longer has this artist under the ID Autotaggerr holds."
		effect = "Approving removes the artist from your collection. Their albums are " +
			"keyed by release, so no file and no album row is affected."
		return problem, effect

	case r.Kind == models.MigrationKindDeleted:
		return r.deletedReleaseSentences(source, files)

	case r.EntityType == models.MigrationEntityArtist && r.SourceType() == models.ManagerTypeLidarr:
		problem = source + " no longer lists this artist under the ID Autotaggerr holds, and " +
			"lists an artist of the same name under another — usually " + source + " moving " +
			"them to a new ID. The two were paired by name, so check it is the same artist."
		effect = "Approving re-points the artist's albums, editions and wants at the " +
			"new ID. Monitoring and follow settings are merged, never dropped. " +
			"No files are touched."
		return problem, effect

	case r.EntityType == models.MigrationEntityArtist:
		problem = source + " merged this artist into another. The collection is keyed " +
			"on an ID that now names a different record."
		effect = "Approving re-points the artist's albums, editions and wants at the " +
			"surviving ID. Monitoring and follow settings are merged, never dropped. " +
			"No files are touched."
		return problem, effect

	default:
		problem = source + " merged this release into another. The collection is keyed " +
			"on an ID that now names a different record."
		effect = fmt.Sprintf("Approving re-points %s at the surviving ID and clears their "+
			"processed marker, so the next run re-reads track IDs from the new release "+
			"and re-tags them.", plural(r.AffectedFiles, "file", "files"))
		if r.AffectedDesires > 0 {
			effect += fmt.Sprintf(" %s follows, and duplicates collapse into one.",
				plural(r.AffectedDesires, "want", "wants"))
		}
		if r.TouchesPinned {
			effect += " One of those files is a manual attachment; a merge renames the " +
				"release rather than substituting a different one, so the pin follows it."
		}
		return problem, effect
	}
}

// deletedReleaseSentences writes a release deletion from what still refers to it.
//
// One fixed sentence used to cover every case, and with nothing on disk it promised to
// mark "0 files" and drop an edition there was none of. The effect is now assembled
// from the references the apply path acts on, so each clause is something that
// actually happens.
func (r Review) deletedReleaseSentences(source, files string) (problem, effect string) {
	what := "this edition"
	if r.Name != "" {
		what = fmt.Sprintf("the edition %q", r.Name)
	}
	if r.AlbumTitle != "" && r.AlbumTitle != r.Name {
		what += fmt.Sprintf(" of %q", r.AlbumTitle)
	}
	problem = source + " no longer has " + what + " under the ID Autotaggerr holds."
	if r.Name == "" {
		problem += " Its title was not recorded before it went, and its " + source +
			" page no longer exists."
	}

	var parts []string
	if r.FilesOnDisk > 0 {
		parts = append(parts, fmt.Sprintf("marks %s as needing re-identification", files))
	}
	if r.OwnedEdition {
		parts = append(parts, "drops the owned edition, so the album stops counting it "+
			"towards completeness")
	}

	switch {
	case len(parts) > 0:
		effect = "Approving " + strings.Join(parts, " and ") + "."
		if r.FilesOnDisk > 0 {
			effect += " The identifiers stay on the files."
		}
	case r.Wants == 0:
		effect = "Nothing in your library refers to this ID any more: no files, no owned " +
			"edition and no want. Approving only closes the entry."
	default:
		effect = "No files or owned edition refer to this ID, so approving changes nothing on disk."
	}
	if r.Wants > 0 {
		effect += fmt.Sprintf(" %s this edition specifically and %s left alone — "+
			"pick another edition for it on the album.",
			plural(r.Wants, "want names", "wants name"), isAre(r.Wants))
	}
	if r.CatalogSelected {
		effect += " The manager still has this edition selected for the album; " +
			"choose another one there."
	}
	return problem, effect
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// diskSentence answers "do I have files for this?" — the question a retirement row
// most needs to answer and the stored row cannot.
func (r Review) diskSentence() string {
	if r.FilesOnDisk == 0 {
		return "You have no files under this album."
	}
	s := fmt.Sprintf("You have %s under this album", plural(r.FilesOnDisk, "file", "files"))
	if r.Editions > 1 {
		s += fmt.Sprintf(", across %d editions", r.Editions)
	}
	return s + "."
}

// filesUnderReleaseGroup counts indexed files whose release belongs to this album.
// Files are keyed by release, so the album's editions are the only route from one to
// the other.
func filesUnderReleaseGroup(db *gorm.DB, releaseGroupMBID string) int {
	var editions []string
	if err := db.Model(&models.CollectionRelease{}).
		Where("release_group_mb_id = ?", releaseGroupMBID).
		Distinct().Pluck("mb_id", &editions).Error; err != nil || len(editions) == 0 {
		return 0
	}
	return countRows(db, &models.LibraryItem{}, "mb_release_id IN ?", editions)
}

// filesUnderArtist counts indexed files under any edition credited to this artist.
func filesUnderArtist(db *gorm.DB, artistMBID string) int {
	var editions []string
	if err := db.Model(&models.CollectionRelease{}).
		Where("artist_mb_id = ?", artistMBID).
		Distinct().Pluck("mb_id", &editions).Error; err != nil || len(editions) == 0 {
		return 0
	}
	return countRows(db, &models.LibraryItem{}, "mb_release_id IN ?", editions)
}

func artistName(db *gorm.DB, artistMBID string) string {
	if artistMBID == "" {
		return ""
	}
	var artist models.CollectionArtist
	if err := db.Where("mb_id = ?", artistMBID).First(&artist).Error; err != nil {
		return ""
	}
	return artist.Name
}

func countRows(db *gorm.DB, model any, query string, args ...any) int {
	var n int64
	if err := db.Model(model).Where(query, args...).Count(&n).Error; err != nil {
		return 0
	}
	return int(n)
}

// plural writes "1 file" / "2 files" — a count the reader can put in a sentence
// without it reading as machine output.
func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
