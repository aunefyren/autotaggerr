# Feature: file import

Loose files on the server into a library — the last piece of the native manager (M6 pass E).
*Import* (admin-only) scans a folder, offers its albums, and for each one asks what folder attach
asks: which release, and which track each file is. What it adds is **where each file goes** — the
library's naming templates ([naming.md](naming.md)) — and **what is in the way**. What lands is a
pinned, tagged library item, exactly what a manual attach would have produced had the file
already been in the library.

## The flow

1. **Scan a folder** (`GET /import/scan?path=`). `modules.ScanImportSource` walks it and groups
   audio files by album folder, folding a disc folder (`CD 02`) into the album above it by the
   shared recogniser. Hidden folders (`.stfolder`, `.@__thumb`) are skipped. The scan reads at most
   5,000 files; past that, the answer is a narrower path. The scanned path goes in the page URL
   (`?path=`, written with `replace`), so Back and refresh find the scan again, and the last five
   are offered as **Recent** chips kept in the browser only (`localStorage`, every access guarded —
   a convenience for the person at the screen, never state anyone else reads).
2. **Identify** — step one of the modal. Each group carries a hint, read in order of trust
   (`modules.importHint`), and says where each part came from (`artist_from`, `album_from`,
   `year_from`), which the modal states as *The files say*:
   1. **the files' own tags** — the value most files agree on, `ALBUMARTIST` before `ARTIST`, the
      original date before the date; a download is nearly always tagged;
   2. **the album folder's own name** (`ParseAlbumFolderName`): `Artist - Album (Year) [FLAC]`,
      `Artist - Year - Album`, `Artist.Album.Year.WEB`, `Artist-Album-WEB-2014-GROUP`;
   3. **the parent folder, only inside the scanned root.** That is the library layout's rule, right
      only for a tree laid out as `<root>/Artist/Album`. It used to apply everywhere, so an album
      directly under the root was searched for by whatever folder the downloads lived in —
      `config`, `complete`, `downloads`. `TestImportHintNeverReadsTheArtistFromAboveTheRoot`.

   The same tag read collects **edition clues** (`ImportGroup.Edition`, the most common value of
   each): barcode, catalog number, label, country, format and the release's own `DATE` (not the
   original's, which every edition shares). The album folder's name — the download's, for a
   download — gives weaker **name clues** (`ImportGroup.NameClues`, `modules.ParseImportNameClues`):
   edition words (`Deluxe`, `Remaster`, `Expanded`, …), a format (`WEB` and the stores → Digital
   Media, `LP` → Vinyl), a country (`Japan` → JP) and a bit depth / sample rate (`24-96`), which is
   shown only, since MusicBrainz has no such fact. A name with spaces is read only inside its
   brackets — `Japan - Tin Drum` names a band, `Tin Drum [Japan]` a pressing; a scene name is read
   whole but for its first token. The modal shows both as *Edition tags* and *The name says*, under
   a folded list of the files by their path in the album folder, headed by the download's name.

   The same name gives the download's **release group** (`ImportGroup.ReleaseGroup`, from the
   download's own name when the album folder's has none), which the review shows in an editable
   field and records on every imported file; see
   [naming.md](naming.md#tokens-read-from-the-file).

   A group whose tags all name one release skips this step and opens on the review; Identify is
   one step back. Otherwise there are two tabs:
   - **Browse** (the default): artist → album → edition, each column narrowing the next. Artists
     come from `/search/artists` with MusicBrainz's description, so same-named artists can be told
     apart; albums from `GET /search/artists/:mbid/release-groups` (any MusicBrainz artist — an
     import is how an artist the collection has never seen arrives), grouped by primary type, the
     one the hint names marked; editions from `/release-groups/:mbid/releases`, each with its
     formats and **track count set against the number of files**. *Only editions with N tracks* is
     on by default and says how many it hid — the count is the one fact that separates the six-track
     CD from the box set of the same album. An exact artist name match and an exact album title
     match are selected for you. The edition is selected only when the tags name it: exactly one
     edition whose barcode matches (or, if none does, whose catalog number does) and whose track
     count equals the files (`editionTheTagsName`). The **Selected** line then says which fact
     picked it; anything less certain is marked and left to the person importing.
     Each edition also lists its labels, catalog numbers and barcode (the browse asks for
     `inc=media+labels`; the barcode comes unasked), and every value that agrees with the edition
     clues is set in `--diff-add-text`. Barcodes compare as digits with leading zeros dropped, so
     a UPC-A, its EAN-13 and its GTIN-14 (`602478023293`, `00602478023293`) are one code; catalog
     numbers ignore case, spaces and dashes. A barcode or catalog-number match is the strong kind
     — printed on one pressing — so the column says how many editions it names, says so if the
     track filter hides them, and opens scrolled to the first; a shared country, date, label or
     format — and anything from the name, whose edition words are matched against the
     disambiguation — is only marked. Each column keeps its selected row scrolled into view.
     A **Selected** line states the pick before *Review mapping*.
   - **Search all releases**: the fielded search folder attach uses, prefilled from the hint, which
     also takes a pasted musicbrainz.org link. Its rows are marked against the same clues; the
     prefill stays artist, album and year, since a store-specific barcode in a field would return
     nothing until cleared.
3. **Review** — step two (`POST /import/preview`). Given sources, the server maps them with
   `MapFilesToTracks` (the folder attach mapper); given rows — the table after someone changed a
   track or ticked Replace — it plans those as they are. Every edit goes back to the server, which
   owns the target path and the conflicts; the table never computes either. The chosen release
   heads the step with **Change release**, and **← Back** (or the finished *Identify* step) returns
   to Identify exactly as it was left: the step stays mounted, hidden, under the review.
4. **Import** (`POST /import`) queues a file-writing job. Move (the default) or Copy is chosen in
   the review.

## Where the source may be

A typed absolute path — the field completes folders as it is typed (`GET /import/folders`,
`modules.SuggestFolders`: children after a separator, case-insensitive prefix matches otherwise, at
most 50, hidden folders only when asked for with a leading dot; library folders are listed but
marked) — checked by `routers.importRoot`: it must exist, and it may be **neither
inside a library nor contain one**. Inside a library its files are already indexed, and moving
them is the job of an *Organise* verb, not an import; containing one would offer the library's own
files for import. Every source in a request must lie under that root.

The routes are admin-only (`auth.RequireAdmin`), for the reason settings are: the request names a
path anywhere on the server, and the job moves and deletes files there.

## Which libraries can take one

Enabled, mounted, and **not managed by Lidarr** (409). Lidarr decides identity there — the same
gate as attach, `libraryIdentityEditable` — and it tracks files by path, so a file placed in its
folders by anything else is a file it does not know. The page lists such libraries disabled, with
the reason, rather than leaving them out.

## Conflicts, and what Replace means

`process.PlanImport` marks each row with what stands in its way:

| Conflict | Meaning | Resolution |
|---|---|---|
| `exists` | a file is already at the target path | Replace, or skip |
| `duplicate` | the library already indexes this track *of this edition* at another path — an MP3 being upgraded to FLAC | Replace, or skip |
| `clash` | two files of this import render one target | fix the mapping or skip one; Replace cannot fix it |
| `other_edition` | the album folder the file renders into already holds indexed files of a *different* edition | **Replace edition** (below) when it is this album's; otherwise an [album folder conflict template](naming.md#conflict-templates), which names only the newcomer's folder, or an album folder template that tells editions apart, or remove that edition first; the row's Replace cannot fix it |
| `unidentified` | the album folder holds audio files Autotaggerr has not identified (never processed, or unmatched), other than this import's own targets | process the library so they are identified — then the check is `other_edition` or nothing — or remove them; Replace cannot fix it |

Clash detection ignores case, so two targets that differ only in case on a case-insensitive
filesystem are caught; over-reporting costs a skip, under-reporting costs a file. A duplicate is
the same *release* track only: a different edition of the same recording is a legitimate second
copy, not a conflict.

`other_edition` exists because the default album folder, `{Album Title} ({Release Year})`, names
the album rather than the edition, so a second pressing renders the first one's folder. Before it,
same-numbered tracks showed as `exists`, and consenting to Replace deleted the first edition's files
while its other tracks stayed behind, mixed in with the new ones — and the layout reads one folder
as one edition everywhere (Lidarr's lookups, folder attach, the disc guard). It outranks `exists` and
`duplicate` for that reason, and `ConflictDetail` names the edition already there. Only indexed files
are known to the index (`Runner.otherEditionIn`, a prefix match on the library's index), so where it
finds none the folder is read too (`Runner.unidentifiedIn`, disc folders included): audio files the
index does not identify are of unknown edition, and may be another, so they block as `unidentified`
with how many there are. One sitting exactly at a target of this import is not counted — that is the
row's ordinary `exists`, which Replace settles without leaving anything mixed in — which is why the
check runs after every target is known. Auto-import goes through the same check, so it never mixes
editions either.
See [naming.md](naming.md#two-editions-of-one-album) for the tokens that keep them apart.

## Replacing an edition

Most libraries hold one edition of an album, so a second one is usually meant to **replace** the
first rather than sit beside it. That is an album-level decision, not a row's, so the review asks it
once, above the table, whenever the library already holds another edition of the release-group
being imported (`Runner.ReviewImport`, returned by the preview as `other_editions`):

- **Keep both** — what an import does unless asked. Possible only when the naming gives each its
  own folder; where it renders both into one, the choice is disabled and says why (the folder
  rule above), so the way on is to replace, or to set an album folder
  [conflict template](naming.md#conflict-templates) — with one, the newcomer gets a folder of its own
  and the edition already there keeps its name.
- **Replace it** — in `--danger-text`, with every file it deletes in the `title`. The request names
  the editions (`replace_editions`); the plan then treats them as gone: their files are no
  `other_edition`, and one at a target is no `exists`, since the edition's consent covers it.

Which editions are offered: those the collection lists for this library and release-group
(`CollectionReleaseCopy`), plus any release found in this import's album folder that belongs to the
same release-group (the collection may not have caught up with it yet). A release of **another
album** that happens to render the same folder is never offered — replacing it would delete an
album nobody asked about — and stays a plain `other_edition`. Unidentified files stay
`unidentified`: their edition is unknown, so they are not part of any edition to replace.

The job keeps the rules the row's Replace keeps. It reviews again when it runs, and refuses to start
if the edition has a file the review did not list (`ImportPlan.EditionFiles`) — deleting it unseen
is not allowed, and leaving it would mix editions. The old edition's files are removed only **after
every file of this import is in place**: a file at a target is overwritten in place (its index row
re-used), and the rest are deleted with every row keyed by their path, folders left empty removed up
to the library root. An import that fails a file or is stopped keeps what is left of the old edition
and says so as a warning on the event. **Auto-import never replaces an edition**: that is a
reviewer's decision, so such an album still waits for review.

**Replace is per row consent**, a checkbox in `--danger-text` whose `title` lists every file it
deletes, and `CheckImportPlan` refuses any conflict without it. The review table is the
confirmation (the style guide's *Review step*), so there is no second dialog.

**The plan is made twice.** The job re-plans when it runs, because the library may have changed
while the import sat in the queue, and refuses a row whose replacements include anything that was
not in the plan the reviewer agreed to (`importRowReady`): a replacement is only ever of something
someone saw.

## Free space

An import the library's filesystem cannot hold is refused, with how much it needs and how much there
is (`ErrImportNoSpace`), when it is queued — so the reviewer hears it at once — and again when the
job starts, since the queue may have run something else meanwhile. A copy needs room for every file;
a move only for files on another filesystem, since a move within one is a rename. 64 MB is kept
spare beyond the files, for the tags written into them. A filesystem that cannot be asked lets the
import through: refusing on a failed probe would block imports for a reason that has nothing to do
with space. `utilities.FreeBytes` and `SameFilesystem` are build-tagged (`statfs` and device numbers;
`GetDiskFreeSpaceEx` and volume names on Windows).

## The job

`Runner.importNow`, one file at a time under the queue's job lock, as job kind `import`
(file-writing, so it is ordered ahead of pending metadata passes):

1. **Transfer** (`modules.TransferFile`). A move is a rename; when that fails (crossing
   filesystems, typically) it becomes copy-then-delete. A copy is written beside the target under a
   temporary name, synced, and renamed into place, so a failed copy never leaves a half-written
   file at the target or costs the file it was replacing. **There is no hardlink mode**: the file is
   tagged once it lands, and tagging a hardlink rewrites the other name's file too — a seeding
   torrent's, typically.
2. **Remove what it replaced**, only after the new file is in place: other files are deleted with
   every row keyed by their path (index, tempo, fingerprint lookup), and a folder that leaves empty
   goes too, up to the library root (a copy of the track elsewhere is often its folder's last file);
   the row at the target itself is re-used, so it keeps its ID.
3. **Index** the file pinned to the chosen track, with its audio hash recorded
   (`PinnedAudioHash`) — the same row `saveCorrelation` writes for an attach.
4. **Tag** it through `retagItem`. A file whose tags fail is still imported and indexed with no
   processed version, so the next Process tags it; moving it back would be the worse surprise.

Then, after a move, folders the move left empty are removed up to — never including — the scanned
root (`modules.RemoveEmptyDirs`). A folder still holding anything (a cover, a cue sheet, a log) is
left alone, which is what keeps this from deleting what the import did not take. The collection is
re-derived for the album's artist (the release-group's credit, the same authority the naming uses)
and the albums whose tags changed go to Plex.

**Media servers then scan.** A refresh reaches only albums a server already holds, and re-reads the
files it knew; every imported file is at a path its servers have never seen — a brand-new album, or
new tracks of one they hold. So after the refresh, each media server linked to the library is asked
to **scan** the library's section (`Runner.scanMediaServers`, the same call Organise makes), once
per import, after the tags are written so the scan reads finished files. The section is asked rather
than the album folder because a server may mount the library at another path than Autotaggerr does,
and Plex scans only folders that changed, so the wide request is cheap. The Plex folder cache then
forgets the folders the import wrote into: "not in Plex" is believed for an hour, and the scan has
just made it stale. A server that will not scan is a warning on the event, not a failed import — the
files are in place, and the server's own scan finds them in time.

The **Activity event** is `file_import`. Each row's `path` is where the file now is and `from`
(`EventItem.From`) where it came from; counters are files imported, replaced and failed. A stopped
job stops between files, never inside a transfer.

## Known limits

- **Extra files are not imported.** Covers, cue sheets and logs stay in the source folder (which is
  why it is then not removed). Lidarr's *import extra files* is the model ([#18](https://github.com/aunefyren/autotaggerr/issues/18)).
- **No AcoustID suggestion yet.** Identification is the release in the tags, or the search ([#20](https://github.com/aunefyren/autotaggerr/issues/20)).

## Tests

`process/import_edition_test.go` (replacing an edition in the folder and in another, the unreviewed
file refusal, a partial import keeping the old edition, another album never offered),
`modules/import_test.go` (grouping, the agreed release ID against real tagged FLACs, transfer and
its atomic replace, empty-folder cleanup, `PathWithin`), `process/import_test.go` (move, tag, pin
and event end to end; copy; replace only with consent, re-using the target's row; clash; the
unreviewed-replacement guard), `process/import_plex_test.go` (the section scan after an import,
and a refused scan as a warning), `routers/import_test.go` (admin gate, source validation, the Lidarr
refusal, preview and the 400s).

## Related

- [downloads.md](downloads.md) — finished downloads from a download client, offered for import.
- [naming.md](naming.md) — where a file goes.
- [attach.md](attach.md) — the identification it reuses, and pins.
- [scanning.md](scanning.md#the-job-queue) — the queue the job runs on.
