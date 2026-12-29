# Feature: processing, drift sync and activity

How files get processed, why most of them get skipped, how upstream MusicBrainz changes are caught,
and how any of it is visible afterwards.

## The four verbs, and why none of them cascades

A library is acted on by exactly four verbs, each available at whatever scope you point it at:

| Verb | Reads | Writes files | Owner |
| --- | --- | --- | --- |
| **Process** | disk + MusicBrainz | **yes** | `process.Runner` |
| **Scan** | the local database + a stat per indexed file (+ a disk walk, when ticked) | no | `collection.Rebuild` |
| **Refresh metadata** | MusicBrainz | no | `mirror.Runner` |
| **Tag files** | the local database | **yes** | `process.Runner` |

**Process** is the full pipeline the app exists for: walk the folders, resolve each file's
metadata, write its tags. It is the only verb that *discovers* a file — one added, moved, or
renamed into a library needs a directory walk to be found at all, and Scan does one only when asked
(see [below](#scan-can-walk-the-disk-when-asked)).

**Scan** re-derives what the collection holds from the files *already indexed* — no directory walk,
no network, no file writes. It is the cheapest of the four, and it is what makes the collection view
agree with the disk when the two have drifted apart. Processing ends with one, so the button is for
when the view looks stale without a run having happened. Ticking the disk walk adds a directory walk
and manager lookups for files without an identity — still no file writes.

Agreeing with the disk means proving each row is still there, not just re-aggregating what the index
last said — see [pruneGoneFiles](#a-scan-proves-its-own-rows), the reason Scan is no longer purely a
database pass.

| | artist | library | everything |
| --- | --- | --- | --- |
| Process | `POST /artists/:mbid/process` | `POST /libraries/:id/process` | `POST /process` |
| Scan | `POST /artists/:mbid/scan` | `POST /libraries/:id/scan` | `POST /scan` |
| Refresh metadata | `POST /artists/:mbid/refresh` | `POST /libraries/:id/refresh` | `POST /refresh` |
| Tag files | `POST /artists/:mbid/retag` | `POST /libraries/:id/retag` | `POST /retag` |

**Scan at library scope is the artists, not the folder.** `owned` is a flag on the release-group,
not a fact per library, so an album held in two libraries is one row, and an artist's *managed by*
is read off every library they have files in. A library Scan therefore re-derives **every artist
with a file in the library**, reading all of their files wherever they sit — the artist scope,
taken for each of them at once. What the library narrows is the part that costs and the part that
concludes: only the library's own files are stat'd, so only its own rows can be proven gone, and
nothing is rewritten for an artist with no file in it. This was documented as impossible until
[#15](https://github.com/aunefyren/autotaggerr/issues/15); the objection assumed a pass reads only
what it writes, and a scoped rebuild has always read the whole index. See
[the scoped rebuild](collection.md#scoping-a-rebuild).

Only the file-writing verbs are gated on a running job (`409`). A metadata refresh is not: it
queues alongside, which is the point of keying mutual exclusion on whether a job writes files
rather than on which runner owns it. Scan is not queued at all — it is a database pass measured in
milliseconds, so it answers inline with what it found instead of sending the caller to the
Activity feed. The exception is a Scan with the disk walk ticked, which is minutes of work and
queues like the others.

**No verb triggers another.** Each does what its label says and stops. Two of the four rewrite
the user's audio files, so a button that quietly does more than it claims is the wrong place to be
clever: *Refresh metadata* used to re-tag every file of a release that had changed upstream, which
made a button about reading capable of rewriting hundreds of files.

The cascade is replaced by a handover. A refresh reports which releases changed; the next
processing run re-tags them in its drift stage, and a user who wants it now presses *Tag files*.

This also means the verbs behave identically whether a cron job or a person invoked them — there
is no "scheduled runs do more" mode to explain after the fact when reading the Activity feed.

See [mirror.md](mirror.md) for the refresh verb and the drift stage.

### Scan can walk the disk, when asked

Scan on its own proves each indexed file is still at its path and deletes the rows it cannot
find, so it sees a file *leave* and never where it went. That asymmetry emptied an album in
production: *Tag files* rewrote twenty files, Lidarr re-imported and renamed them, and the next
Scan deleted twenty rows for files that were intact one folder over. Every later Scan had nothing
left to look at, and a Lidarr sync does not walk either, so the album stayed empty until something
ran Process over the artist.

Every Scan button therefore opens a dialog (`ScanDialog.tsx`) with one option, **Look for new and
moved files on disk**, unticked by default. Ticked, the request carries `{"walk_disk": true}` and
the pass is queued (`process.DiscoverAll` / `DiscoverLibrary` / `DiscoverArtist`, `202`) instead of
answered inline. It records a `discover_files` event, with the ordinary collection scan as its child
stage:

1. **Walk** the scope — every enabled library, one library (enabled or not, as Process on it is),
   or the artist's folders as derived for an artist Process (`collection.ArtistTargets`).
2. **Carry moved rows.** An indexed row whose file is gone and an unindexed file that share a
   size and modification second are the same bytes at a new path, and the row moves whole —
   identity, pin and processed version included — without asking anyone. A move that rewrote the
   file (across filesystems, or copy-then-delete) resets the time, so rows left unpaired are tried
   again on **size, file name and album-folder name**: a rename keeps the time, a copy keeps the
   names, and neither key has to be loose enough to cover the other. Only a pairing that is
   **unique on both sides** is taken; anything ambiguous falls through to step 3, because carrying
   an identity onto the wrong file is a mistag, and resolving costs one lookup.

   **A scoped walk looks outside its scope for what it lost.** The artist's folders as indexed do
   not include the folder a manager moved an album *to* when it filed it under another artist, so
   the rows vanished without their files appearing, and the Scan after pruned them. When a narrowed
   walk is left with vanished rows it could not pair, it lists the rest of the library and tries
   the same two keys against the unindexed files there (`carryFromElsewhere`). It only lists and
   stats — the whole library, but only when something vanished unpaired — and it only *carries*:
   nothing outside the scope is resolved through the manager or indexed for any other reason.
3. **Resolve the rest** — unindexed files, and rows with no release or an `unmatched` status —
   through the library's manager. Pinned rows are never asked about.
4. **Scan**, as it always does, on what the walk recorded. Its prune now only deletes rows that
   really are gone. The order is the point: run the other way round, the prune deletes a moved
   file's row before the walk can carry it.

A **library** walk carries moves within that library only. A file moved into a *different*
library is a gone row on one side and an unindexed file on the other, and only the walk over every
library sees both; the library walk resolves the new file through its manager instead, and leaves
the old row for that library's own Scan.

It **writes no audio file**, which is what keeps it Scan rather than a second Process. A file it
resolves is recorded with a blank `processed_version`, so the next Process will not skip it as
unchanged and tags it then (`shouldSkip`). Moved files keep their version: their bytes, and so
their tags, did not change.

The job is ordered ahead of pending metadata jobs like the file-writing verbs (`aheadOfMetadata`
in `queue.go`), because it is what someone presses when an album has gone missing.

### A verb that does nothing says why

The verbs feed each other — Process → `library_items` → Scan → collection rows → *Sync from Lidarr*
→ catalog columns — so on a cold install only Process has an input and every other verb reports an
honest zero that reads as a dud. `0 artists, 0 albums` is true and tells nobody anything.

Each of the two that can find nothing now names **which input was missing**, and only when it found
nothing: `RebuildStats.EmptyReason` and `SyncStats.EmptyReason`, both blank whenever the pass had
something to work from. A reason on a working pass would be worse than none, because it would be
wrong.

| Verb | Reason | Means |
| --- | --- | --- |
| Scan | `ScanEmptyNoFiles` | nothing is indexed — Process has never run |
| Scan | `ScanEmptyNothingMatched` | files are indexed, none resolved to a release |
| Scan | `ScanEmptyArtistNoFiles` | the artist-scoped version of either |
| Sync | `SyncEmptyNoManager` | no enabled Lidarr manager |
| Sync | `SyncEmptyNoManagerCredentials` | a manager row with no URL or key |
| Sync | `SyncEmptyNoArtists` | the collection is empty |
| Sync | `SyncEmptyNoneManaged` | there are artists, but none is Lidarr's |

The mirror's was the worse case, because `SyncLidarrWith` returns before making a single HTTP call
when nothing is `managed_by` lidarr/mixed — so "there was nothing here to mirror" and "Lidarr was
asked and had nothing" were the same Activity row, with opposite fixes. The last two are worth
separating for the same reason: one wants Process, the other wants the artist's manager changed, or
is simply correct forever on a native-only install and should stop reading as a fault.

The reason is **appended to the summary, not substituted for it**, and the status stays `ok`.
Nothing failed; there was nothing to read. Scan answers inline, so its reason reaches the page as
`empty_reason` on the response and is shown in place of the zero-count toast.

Ahead of all that, the Collection page **disables a button whose only outcome is that zero**, with
a title saying what is needed first: *Scan* and *Tag files* when `Summary.Indexed` is 0, and *Sync
from Lidarr* when no artist in the collection is Lidarr-managed. `Indexed` is counted per
`Status()` call rather than tracked, because a run is not its only writer — pruning, a library being
removed and a manual attach all move it, and a stale count would disable a button that works. An
unfetched status disables nothing: only a fetched zero does.

`no_edition` is the precedent ([collection.md](collection.md#an-album-with-no-edition-selected)):
it exists so "the counts disagree because nobody chose an edition" cannot read as "the manager is
stale". This is the same idea one level up.

### Where the buttons are

Every scope offers its full set, so the same four words mean the same four things wherever they
appear:

- **Collection** — all four, collection-wide.
- **Artist** — all four, narrowed to that artist, plus *Re-correlate*.
- **Release-group** — *Re-correlate* only. The four verbs have no album scope; the repair does,
  because one album is the unit that drifts.
- **Libraries** — all four per library, plus *Organise* and *Re-correlate*.
- **Activity** — *Process all libraries* only. Activity reports work; it is not where work is
  chosen. The one exception earns its place because "nothing has happened yet" is a state that
  page has to answer for.

The word for the full pipeline used to be *Scan*, and *Scan* used to be called *Rebuild from
library*. Runs recorded under the old event type (`scan`) are rewritten to `process` once, at
startup, by `events.MigrateLegacyTypes` — otherwise the feed would file old runs under a verb that
now means something much cheaper.

## The processing runner

`process.Runner` is shared by the cron job and the API. (It used to have a third caller: an
`autotaggerr_process_on_start_up` config key that ran a full pass at boot. That key is gone — it
predates the UI, and a scan is now a button and a schedule, so a restart no longer walks the whole
library unattended.) Every background verb —
processing runs, re-tags, and metadata refreshes — is enqueued onto **one serial job queue**
drained by a single worker (see [the queue](#the-job-queue)), so exactly one runs at a time and the
rest are shown as pending rather than dropped. `Status()` reports that queue alongside the last
run's summary.

The Go package is `process`, after the verb it owns. It was called `scan` until the rename, after
the folder walk that is *Process*'s middle stage — a name that collided with *Scan* once the verbs
were split. Some identifiers inside it still carry the older word (`components.ScanLibrary`, the
`scanRunner` variable in `main.go`); they are the walk, not the *Scan* verb, which is
`collection.Rebuild`.

| Endpoint | Purpose |
|----------|---------|
| `POST /process` | process every enabled library |
| `POST /libraries/:id/process` | one library |
| `POST /libraries/:id/scan` | re-derive the artists with files in one library; `walk_disk` walks it first |
| `GET /process/status` | the job queue plus the current/last run summary |
| `POST /refresh` | drift sync (below) |
| `POST /retag` | re-tag every indexed file |
| `POST /artists/:mbid/process` | one artist's folders (below) |
| `POST /artists/:mbid/scan` | re-derive one artist from the index (below) |
| `POST /artists/:mbid/refresh` | one artist's metadata (below) |
| `POST /artists/:mbid/retag` | one artist's files (below) |

`collection.Rebuild` — the *Scan* verb — runs automatically at the end of every processing run and
drift sync, so the collection view stays current without anyone pressing anything.

## Scopes

Every processing run goes through a `process.Scope`: a title, per-library `Target`s, and any detail worth
recording about what narrowed it. A whole-library run is a scope whose targets have no roots, so a
partial run is not a second code path — it is the same run with fewer folders in it.

The distinction that makes it safe is between the folder **walked** and the folder files are
**resolved against**. `components.ScanLibraryRoots` narrows only the walk; `library.Path` stays the
correlation root, because the path convention the manager reads
(`<root>/<ARTIST>/<ALBUM>/…`) is anchored there. Passing the narrowed folder as the root instead
would make every file one segment too shallow.

A partial run does **not** stamp the library's `last_scan`. It says nothing about the rest of the
library, and letting it bump the timestamp would make a library look freshly processed while most of
it had not been read for weeks.

Scopes narrower than an artist (a release-group, one album folder) need a new constructor, not new
machinery.

### The stages that never see a folder

A processing run is defined by the folders it walks, but two of its phases work from the **index** instead:
the refresh stage picks releases off the metadata cache by TTL, and the
[drift stage](#drift-sync) re-tags every indexed file of a release that changed. Neither has a
path in hand, so for a long time neither consulted the scope at all — pressing *Process* on one artist
force-fetched every expired release in the collection and then rewrote whatever had changed
anywhere in it. The everyday symptom was a log full of writes to artists the user had not asked
about.

`scan.scopeFilter` is what both now go through:

- Only the **run over every library** (`Scope.All`: the scheduled run, the startup run, *Process
  all*, and the disk-walking *Scan* of every library) admits everything. That run is the one that is
  *supposed* to carry the collection's drift; narrowing it would leave releases nothing ever refreshed.
- **Every other scope is narrowed**, a whole-library one included: it admits a file only in a library
  the run covers, and within it only under the walked roots (`pathInScope`, the same predicate the
  prune and force-recorrelate paths use). A library named with no roots is in scope in its entirety,
  so a mixed scope behaves per library.

A whole-library scope names no roots, and for a while that alone made it count as unnarrowed — so
pressing *Process* on one library refreshed every expired release in the cache and re-tagged drifted
files in every *other* library ([#14](https://github.com/aunefyren/autotaggerr/issues/14)). The flag is
explicit rather than inferred from "every enabled library is named" because the set of enabled
libraries can change between enqueueing a job and running it.

The refresh stage narrows by resolving the scope's own releases from `library_items` and
intersecting them with the due list (`narrowDue`). That is the cost half of the fix: on a cold
cache every entry on that list is a second of the global MusicBrainz rate limit, which made the
cheapest-looking button in the app quietly the most expensive. If the scope cannot be resolved the
run falls back to the **full** due list — refreshing too much wastes rate limit, refreshing nothing
silently disables the drift detection the stage exists for — and the file writes stay gated by the
same filter regardless, so the fallback cannot widen what gets written.

The drift stage filters **per file, not per release**: the same edition can be held twice, in two
libraries, and only one copy may be in scope. A release out of scope is still counted as checked
and changed, with no files against it — that is true of the metadata whatever folders were walked.

## Per-artist actions

The four verbs on the artist page, all narrowed versions of work the app already does to the whole
collection. They exist because the library is the wrong unit for a fix: noticing one artist is
wrong should not cost a cold run. They differ in what they re-read, cheapest first:

| Action | Walks disk | Hits MusicBrainz | Use when |
|--------|-----------|------------------|----------|
| **Scan** (`scan`) | no | no | the albums shown for this artist look out of date |
| **Tag files** (`retag`) | no | no | the tagger profile changed, or a file was edited outside Autotaggerr |
| **Refresh metadata** (`refresh`) | no | yes, TTL ignored | a release looks wrong upstream, or a new album should have appeared |
| **Process** (`process`) | yes | as needed | files were added, moved or changed on disk |

Each takes `?library=` to act on one library's files, which is what the artist page sends when it is
read in a library (see [the library view scopes the actions](collection.md#the-library-view-scopes-the-actions)).

The three queued ones go through the same [job queue](#the-job-queue) as a collection-wide run,
report through the same `GET /process/status`, and record the same `process` / `tag_files` events
with the artist named in the payload. `scan` is not queued: it re-derives from the index and
answers with what it found (see [the scoped rebuild](collection.md#scoping-a-rebuild)).

`refresh` ignores the cache TTL on purpose. Asking by hand is not helped by "it was checked
recently"; narrowing to one artist is what keeps that affordable within the MusicBrainz rate limit.

A fifth, heavier action — **force re-correlate** (`recorrelate`) — exists for Lidarr-managed files
that diverged from Lidarr's current selection. It is `process` with `Scope.Force`: it busts the Lidarr
caches, clears `Pinned` on Lidarr-governed items in scope, and re-walks **ignoring skip-unchanged**,
so a healthy `ok` item whose upstream release changed is actually rewritten. Scoped per artist,
release-group (`collection.ReleaseGroupTargets`, narrowed to album/disc folders so one album's repair
does not re-walk the discography) or whole library, via
`POST /{artists|release-groups}/:mbid/recorrelate` and `POST /libraries/:id/recorrelate`. See
[collection.md](collection.md#manager-authority--lidarr-owns-identity) for why it is needed.

#### The three re-correlate buttons

One per scope: the artist header, the release-group header, and the Libraries table. All three open
the same `RecorrelateDialog` — one component, because the three differ only in *how much* they
touch, and a copy of the wording per page is how a verb comes to mean three things.

- **It is not one of the four.** On the artist page it sits outside that group, in `--danger-text`
  (the ghost-destructive treatment the Remove button already uses), because it rewrites tags and,
  under Lidarr, discards work done by hand. The four verbs each do what their label says and stop;
  this one deliberately does more.
- **The pin warning follows the actual manager.** `prepareForceRecorrelate` clears pins only for
  libraries a *Lidarr* manager governs, so `discardsPins` is passed per scope rather than printed
  everywhere. A warning about work that does not happen is as misleading as no warning at all.
- **The album button stays visible with nothing on disk**, disabled, saying so. It is the control
  that explains why it cannot run; hiding it would leave the user looking for it (see
  [style-guide.md](style-guide.md#components), *Disabled means "not now"*).

The narrow two are what the [membership fix](collection.md#the-same-rule-applied-to-membership)
unblocked. Before it, an album whose files had all gone `unmatched` — one stale Lidarr trackfile
cache does it — resolved to no folders, so both refused to start and the only form that would run
was the library-wide one, which discards every manager-governed pin in the library.

### Finding an artist on disk

Nothing stores an artist → file link — `library_items` know their release, not who made it — so
`collection.ArtistTargets` derives it:

```
artist -> release-groups (credit links, so collaborations count)
       -> owned editions (collection_releases)
       -> files          (library_items.mb_release_id)
       -> folders        (the artist segment of each file's path, via
                          utilities.ExtractArtistNameFromTrackFilePath)
```

Derived is the right answer, not a shortcut: a stored column would need backfilling, would go stale
the moment a file is re-attached to a different release, and still would not know about the second
artist on a collaboration.

The folder step **reads** the artist segment from real files rather than guessing it from the
artist's name — the folder is whatever the user called it (`Beatles, The`), which no amount of
normalising a MusicBrainz name reproduces. An artist split across two libraries yields one target
per library; a whole discography under one folder collapses to a single walk.

An artist with no indexed files therefore resolves to nothing, and `process`/`retag` refuse with a 409
rather than reporting a silent zero. `refresh` still runs: there is a catalogue to re-read even
when nothing is owned.

## Skip-unchanged

A file is skipped when its index row is `ok`, its size and mtime are unchanged, the running app
version still matches `ProcessedVersion`, the correlation came from the library's current manager
(`CorrelatedByManager`), **and** it was tagged under the library's current tag settings
(`TaggedWith`). This is what makes repeat runs cheap.

Three of those five are deliberate escape hatches, because nothing about the *file* changes when the
app's behaviour does:

- **Version gate** — an upgrade that changes tag logic re-processes everything exactly once.
- **Manager gate** — swapping or disabling a library's manager re-correlates its files, so
  `correlation_source` stops reporting the manager that is no longer in the loop. Without it a
  run walked straight past those files forever.
- **Tag-settings gate** — `components.Tagger.Fingerprint` hashes whether the tagger writes and every
  setting the writers read: the tagger profile's, and the library's BPM settings. Editing a profile,
  pointing a library at another one, or turning *Write BPM* on therefore reaches every file on the
  next Process. Without it Process walked past them all and only *Tag files* applied the change —
  which reads as Process being broken, since it is the verb whose job is to tag. The fingerprint is
  stamped by Process on success (`recordItemTagged`) and by every re-tag, and hashed from the
  settings struct itself, so a setting added later is covered without being listed anywhere.

Each gate costs one full re-process of the library the first time it trips, which is the intended
trade: correctness once, speed thereafter. Adding a gate's column has the same effect as a version
bump on the first run after upgrading, since existing rows have nothing recorded. The re-process
reads MusicBrainz and Lidarr through their caches, so it costs disk, not rate limit.

**Pinned items are exempt from the manager gate.** A manual attachment (`routers.saveCorrelation`
sets `pinned`) is not the manager's to redo, and re-correlating one would overwrite the MB IDs the
user chose by hand.

**A newly analysed tempo is a reason not to skip.** Tempo analysis stores a result without touching
the file, so for a library that writes BPM, a file whose stored tempo is newer than
its `last_scanned_at` is processed once more (`tempoPending`). See
[tempo.md](tempo.md#reaching-the-file).

### Process carries moves too

A Process resolves what its walk finds and prunes what it does not, so a moved file used to be a
deleted row plus a fresh resolve: the identity re-asked, a manual pin lost — and under an artist
scope the new folder was never visited, so an album a manager filed under another artist simply left
the collection until a full run. `components.CarryMovedFiles` now runs per target **before** the
walk: the same carry as above, the same look outside a narrowed scope, so the walk then meets the
moved files as indexed and unchanged. It only stats and lists when something in scope has vanished.

What it could not pair is handed to the prune after the walk as its candidate list, so a run does not
stat every indexed file twice; each candidate is still re-checked, since a file can reappear while
the walk runs. If the carry step fails, the prune checks everything as it always did. The tagging
activity counts *Files moved* beside *Files removed*.

## Pruning files that are gone

`library_items` is keyed by **path**, and a run only ever writes rows for files it finds — so for a
long time nothing removed one. A file that a manager moved, renamed or deleted left its row behind
with its release still set, and `collection.Rebuild` counts exactly those rows
(`ownedItemRows`: correlated and not `unmatched`, no existence check). The library therefore kept owning albums
it no longer had, under whatever artist the *old* path had resolved to. Lidarr moving an album
between artist folders is the everyday way to produce one.

Nothing self-healed it, either: `collection.ArtistTargets` derives the folder to re-walk *from the
stale path*, and walking a folder that no longer exists yields an empty walk rather than an error, so
every later run confirmed the ghost by never visiting it.

`scan.pruneMissingItems` runs per library at the end of its walk. It is an **existence check over the
index**, not a diff against what the walk visited — deliberately, because the narrowed scopes (one
artist, one release-group) visit a subset of a library and must conclude nothing about the rest of
it. Rows outside the walked roots are never candidates; `pathInScope` is the same predicate the force
re-correlate verb uses.

Three guards are the whole design, because the failure mode is deleting a library's index rather
than a few rows:

- **It runs only after a successful walk.** A walk that failed partway is exactly the case where
  "the file is not there" means "we could not look".
- **The library root must exist.** An unmounted library, or one whose path moved, stats as "every
  file is gone" and would otherwise empty its own index. An unavailable library refuses the whole
  pass. A **scope** root is held to the per-file standard instead: an artist-scoped run derives its
  root from the *indexed* paths, so deleting an artist's whole folder — what a manager does when it
  deletes the artist — hands the pass a root that no longer exists. Refusing there left those rows
  permanently, since the scoped run could not prune them and only a whole-library run (whose root is
  the library, which does exist) could reach them. With the library mounted, a missing sub-root is
  proven absence; anything other than "not there" still refuses.
- **Only `fs.ErrNotExist` counts as gone.** A permission error, an I/O error or a dead network mount
  leaves the row alone. Absence has to be proven, not assumed — a wrong deletion is the one reading
  that cannot be recovered from.

A **pinned** row is a manual attachment, so pruning one loses authored state. It still goes — the pin
identifies a file that no longer exists — but it is counted and logged separately, because "your
manual attachments went away" is not something a user should have to infer from a file count.

The count rides the run's event as `files_removed` and appends a `· N removed` clause to the summary
line only when something actually went. A move is delete-plus-create to a path-keyed index, so a
moved file loses its pin; carrying pins across a move (matching on size + mtime) would be a separate
feature.

### A Scan proves its own rows

`process.pruneMissingItems` above runs once per Process, after a walk. It used to be the *only*
place a gone file's row was ever removed, which meant Scan — pressed specifically because the
collection view looked stale — re-derived from exactly the same stale rows and reported the same
stale answer. A Lidarr-deleted artist whose whole folder went with it could not be fixed by Scan at
all: nothing had walked the tree since the deletion, so nothing had pruned it.

`collection.pruneGoneFiles` closes that gap without giving Scan a walk. It runs inside
`rebuildTx`, immediately after the pass reads the index rows in its scope and before anything is
aggregated from them: each row is `os.Stat`'d, and the ones that prove gone are deleted before
`collection.Rebuild` counts what is owned. It is a stat per row, not a directory walk — cheap enough
to stay inline on the artist scope (a handful of files) and on the collection-wide button (bounded
by however many files are indexed), unlike a full re-walk of every library.

It carries the same two guards `pruneMissingItems` does, adapted to having no roots to check:

- **A library that fails to stat is unavailable, not empty.** Every row under it is presumed present
  rather than checked — the same reasoning as the walk-based prune's root guard, applied per library
  since a Scan has no walk to have already proven the library reachable.
- **Only `fs.ErrNotExist` on the file itself counts as gone.** A permission or I/O error leaves the
  row alone.

It needs no folder-existence check at all, and that is the one place it is simpler than the
walk-based prune: it stats each file's own path directly, so an artist's whole folder disappearing
is just every one of that artist's files individually proving gone — there is no intermediate
"scope root" to reason about the way `pruneMissingItems` has to for a narrowed Process.

Scoping matches the rebuild it runs inside: only rows `bounds.inScope` admits are checked, so an
artist-scoped Scan proves nothing about a different artist's files, the same rule
[`RebuildScoped`](collection.md#scoping-a-rebuild) already holds for every write it makes. A
library-scoped Scan narrows it once more (`bounds.proves`): its artists' files in *other* libraries
are aggregated but not stat'd, so it proves nothing about a library it was not pressed on. A pinned
row still goes — the pin identifies a file that is no longer there — logged separately from the
plain count for the same reason as above.

The count lands on `RebuildStats.FilesRemoved`, rides the Scan event's `files_removed` detail and
its own `Files removed` stat, and appends a `· N file(s) removed` clause to the summary line. It is
additive with the walk-based prune, not a replacement for it: a Process still needs to *discover* a
file Scan was never shown in the first place.

## The collection stage

A run ends by re-deriving the collection and then refreshing the manager mirror —
`collection.Rebuild` followed by `collection.SyncLidarr`, reported as the `collection` phase.

Both now run **before the event is finished**, which is the point. A rebuild that moved an album
between artists is news, and it used to happen after `events.Finish` had already written the run —
so the run that caused it could not report it. The event carries `credit_changes` (see
[collection.md](collection.md#removing-a-credit)) and a `· N credit change(s)` clause on the summary
line when something moved.

The **order is load-bearing**: the mirror only syncs artists that are already collection rows, so an
artist the rebuild just discovered — which is how an album re-credited upstream reaches its new
artist — is in the mirror's scope only once that rebuild has committed. Reversed, every such artist
would wait a full extra cycle for their catalog, looking unmanaged in the meantime.

The mirror had been reachable only from `POST /collection/sync-lidarr`, which meant the catalog block
was stale by default: every disk/catalog comparison on an artist page was against whenever somebody
last pressed a button, and `CatalogChecked` had never been true for an artist nobody had synced by
hand.

**Only full-library runs mirror, and only against their own managers.** `lidarrManagersInScope`
decides both the mirror and the ghost-album repair before it. It reuses `Target.full`, the same
predicate that decides whether a library may claim it was scanned: a run too narrow to update a
library's processed time is too narrow to be worth a mirror, so a per-artist or per-release-group
button never waits on one. Of the libraries a run covered in full, only the enabled Lidarr managers
governing them are reached (`SyncOptions.ManagerIDs`, `RepairOptions.ManagerIDs`). Processing a library
with no Lidarr therefore sets no Lidarr refreshing and mirrors nothing, and a library governed by a
second Lidarr leaves the first alone. The run over every library reaches every manager.

A pass that leaves an enabled Lidarr out sees only part of the listing, so it holds back the
conclusions that need all of it:

- It **retires nothing** for an artist an out-of-scope manager was last seen holding (its
  `ManagerLink` rows), because an album only that manager lists is not gone.
- It **reports no artist as unknown** and runs no artist re-key pairing. An artist the in-scope
  managers do not list may be in the one never asked, including one added there since it was last
  read. The next pass over every manager decides.

Naming every enabled manager is the same as naming none. The repair's own re-sync after a refresh
carries the same manager list.

## Drift sync

Catches upstream MusicBrainz changes and re-tags the files a processing run would skip.

- `MusicbrainzDueForRefresh` finds expired cache entries.
- `RefreshMusicBrainzRelease` force-fetches and compares the old and new `hashRelease` (sha256 of
  the payload) → changed or not.
- `process.Runner.SyncDrift` enqueues onto the shared [job queue](#the-job-queue), refreshes what is due, and for changed releases
  re-tags the affected `library_items` from their stored correlation via `TagResolvedFile` plus the
  library's tagger — refreshing each item's on-disk identity afterwards so skip-unchanged stays
  correct.
- Inside a processing run, the same re-tag is confined to that run's scope; see
  [the stages that never see a folder](#the-stages-that-never-see-a-folder).

Surfaced as "Check for updates" on the Activity page, with a `tag_files` event carrying releases
checked/changed, files re-tagged and errors.

**A re-tag records its outcome, like any other attempt on a file.** `retagItem` writes the same
three facts `components.recordItem` does: a successful write sets `status = ok` and clears `error`,
`last_error_at` and `last_error_transient`; a failed one records them. It has to, because the
re-tag is frequently *the thing that repairs* a file that failed a scan — a path that updated only
the timestamps left the row reporting a failure that no longer existed, and said nothing at all
when the re-tag itself failed. Two details follow the pipeline exactly: `processed_version` is not
stamped on a failure, so the next run re-attempts the file for free, and a file with no correlation
(an unmatched one) is left alone rather than relabelled as an error.

## Activity events

`models.Event` (`type`, `status`, `started_at` as the sort key, `finished_at`, `title`, `summary`,
`details` JSON via a gorm serializer, optional `ref_type`+`ref_id`), with `events.Begin` /
`Finish` / `Prune`. Processing runs prune to the newest 200.

`GET /events` (filter by type/status/parent, paginated) and `GET /events/:id`. The **Activity** page
is a flat reverse-chronological feed with status pills, a live banner, a "Process all libraries"
button and a click-through detail modal (stat grid, per-file detail).

**Duration is derived, never stored.** The feed's Duration column and the detail modal both compute
it from the row's own `started_at`/`finished_at`, so every event type has one — including the ones
whose emitter never thought about it, and every row already in the table. `process` and `mb_mirror` used
to also write a `details.duration` string; that was the only reason those two had a figure and the
other five did not, and it has been removed rather than copied into the rest. A running event counts
up in the same format as the banner's elapsed counter; an event with no finish stamp reads `—`.

A column of durations is deliberately all there is. "Where did the four hours go?" used to be
answered by a share-of-time bar over the stage list, and that list is gone; the same question is now
answered by reading down one column, which needs no separate visualisation and works for a
hand-pressed activity as well as for a run's. If that turns out not to carry it, the place for a
segmented band is a run's own modal, over the cascade it spawned — not the feed.

Emitted today: `process`, `count_files`, `tag_files`, `collection_scan`, `lidarr_sync`,
`mb_mirror`, `mb_migration`, `plex_refresh`, `health_check`, `artwork_refresh`
([artwork.md](artwork.md)) and `tempo_analysis` ([tempo.md](tempo.md)).

### A run spawns activities; each one is a row

A processing run does several distinct things, and for a long time reported as one row. That row was
the *walk's* counters — processed / changed / tags written — so a run read as a tagging event with
the other stages missing, and each of them had nowhere to put what it found: they went into
`details.*` keys nothing rendered.

Each stage records **its own event**, linked to the run by `Event.ParentID`:

| Stage | Event type | Recorded |
| --- | --- | --- |
| counting (`countFiles`) | `count_files` | always |
| refresh (`mirror.RunStage`) | `mb_mirror` | always |
| the walk **and** the drift re-tag | `tag_files` | always |
| Plex | `plex_refresh` | when an album was touched and Plex is configured |
| identity changes | `mb_migration` | **only when something was found** |
| collection scan | `collection_scan` | always |
| manager mirror | `lidarr_sync` | full-library runs covering a Lidarr-governed library, or every library |

The run's own row keeps what only it knows — the scope, what narrowed it, the roll-up summary and
the overall outcome — and **carries no detail rows at all**. Every row belongs to the activity that
produced it, so opening a run does not show the same file twice.

Four things are load-bearing here:

- **A cascading activity is identical to a pressed one.** Both go through the same emitter, carry the
  same counters and render as the same row; the run only changes what the row *belongs to*. So the
  run's tagging stage is `tag_files`, the type the *Tag files* button records, and its collection
  scan goes through `collection.RecordScanUnder` — the same call the *Scan* button makes with no
  parent. Two emitters for one verb is how the same work ends up reported with different words in it
  depending on what started it.
  The walk was kept apart as `process_files` for a while, on the grounds that a stage nobody pressed
  should not appear under a verb's name. That held while a stage row had nothing on it saying where
  it came from; the feed [names every row's run](#the-feed-is-flat) now, and the split had become two
  entries in the type filter for one thing. Old rows are rewritten by `events.MigrateLegacyTypes`.
- **Tagging is one activity, however the run reached the file.** The walk finds files changed on
  disk; the drift pass rewrites files whose release changed upstream. They ran as two events, which
  put the walk's counters beside a row whose only content was a list of release MBIDs — the same
  releases the metadata refresh had already listed, one row each. Now the two halves share one event
  and are told apart by `EventItem.Phase` (`""` and `drift`), which the detail list groups by. A
  release row survives only when it actually caused a write, and carries how many files it caused.
- **Counting is its own activity.** `CountSupportedFiles` walks every root before the run starts, to
  size the bar. On a cold library that is minutes of disk with the bar reading `0 / 0` — the shape of
  a hang — and it happened inside the refresh phase, so nothing said what was going on.
- **An empty migration queue records nothing.** Draining it is one indexed query; a row per run
  saying "0 applied" would bury the runs that actually re-pointed a record.

The **Scan verb** (`collection.Rebuild`) records `collection_scan` whether it was pressed on its own
or ran as a stage. It answers its HTTP caller inline, which is why it recorded nothing for so long —
but being fast is not the same as being uninteresting, and a pass that can move an album between
artists left no trace. `collection.RecordScan` (top-level) and `RecordScanUnder` (owned by a run) are
one function, so the artist, collection-wide and cascading scopes cannot drift into three summaries.

**Retention counts runs, not rows.** `events.Prune` keeps the newest **parentless** events and
cascades their stages and every detail row belonging to either. Counting rows would cut history by
however many activities the runs happened to spawn — and worse, several stages call `Prune` as they
finish, so a long run would have deleted its own earlier stages out from under itself.

Two config keys size it: `autotaggerr_event_retention` (runs kept, default 200) and
`autotaggerr_event_detail_retention` (detail rows per event, default 500), both on **Settings →
Logs & Activity**. They trade history against database size, which is why they are two knobs and not one
— the run count is what a longer audit trail needs, the detail cap is what dominates the table's
size on a busy library. Both are `restart`-tier: see below for why that is deliberate.

**Or by age.** `autotaggerr_event_retention_days` (default `0`, off) switches retention from a count
to a period: runs from the last that-many days are kept and older ones go, with the run count
ignored. A count lets a busy week silently evict a quiet month, and "keep 90 days" is what someone
asking for history usually means. It is process-wide (`events.SetRetentionDays`, set at startup)
rather than a figure each caller passes, because every writer of the feed prunes it — the
processing, metadata, artwork, tempo and health passes — and one of them pruning by age while
another pruned by count would keep whichever ran last's idea of history.

Both runners that write these tables — `process.Runner` and `mirror.Runner` — read the *same* two
keys, resolved once at construction. They prune and fill one pair of tables, so different figures
would make the feed's depth depend on which verb happened to run last. Resolving at construction
rather than per pass also means a settings edit applies from the next run, so the "showing 500 of
3120" pair stays true for rows already collected. A non-positive value falls back to the default
rather than meaning "keep nothing", which would silently empty the feed after one run.

### An interactive re-tag is its own run

`RetagItems` — the write half of [manual attach](attach.md) — records a top-level `tag_files` event,
titled by how many files were in the batch (*Tag 1 attached file*, *Tag 12 attached files*). It is
not parented, because nothing spawned it: someone pressed *Attach* and this is what that did.

It reports three figures, and the middle one is the reason they are three rather than two: files
re-tagged, files **already correct**, and failures. Attaching an album to the release its files
already carried writes nothing at all, and a summary that could only say "0 re-tagged" would read as
a failure of the thing that just succeeded. Only the first and last get [detail
rows](#per-file-detail) — a row per unchanged file would be a list of things that did not happen.

Two things it deliberately does not do:

- **It does not re-derive the collection.** `finishRefresh` does, for the queued re-tags, but the
  attach handler already calls `Rebuilder.Request()` when it saves the correlation
  (`routers.saveCorrelation`), so doing it here too would re-derive the whole collection a second
  time per attached album to learn nothing new.
- **It does not open an event for an empty selection or a refused lock.** Both return before writing
  anything, and a run in the feed that touched no file is worse than no run at all.

Its Plex refresh is parented under it, like every other run's. That is the point of the event as much
as the summary is: the refresh already had a row, and without a parent it appeared in the feed beside
work the feed did not otherwise contain.

### The feed is flat

`GET /events` lists **every activity**, newest first: one row per thing that happened, at the time it
happened, whether a user pressed it or a run spawned it. `nested=0` returns runs only, for a caller
that wants the old shape.

It used to list runs and hide their stages behind a disclosure. That made a cascading activity a
lesser kind of thing than a pressed one — a stripped row with no timestamp of its own, reachable only
by expanding — and put its detail behind a row, a modal, a stage list and a second modal. The rows
are all the same kind of thing; only the ordering key is shared.

Relation is therefore **annotated, not structural**:

- `parent_title` on every row a run spawned, so "Tagging" says which run it came from.
- `child_count` on a run, so it can offer to narrow the feed to what it spawned.
- `parent=<id>` returns **one cascade** — the run and everything it spawned, the run included,
  because "show me this run" without the run answers a narrower question than it was asked.

In the UI those become the **run rail** (see [the style guide](style-guide.md#components)): a line in
the left gutter joining the rows of one cascade, capped by a dot on the run, which sits at the bottom
of its group because it started first. The rail carries the relationship when the rows are adjacent —
one job runs at a time, so they usually are — and the run's name under the title carries it when a
health check or a hand-pressed refresh has run in between. Hovering any row lights the whole cascade;
a colour per run would need two hundred hues on a full page, and colour here is spent on status.

The cost is honest and worth stating: a page of 50 is 50 activities, not 50 runs, so the feed holds
less history per screen than it did. The type filter and `parent` carry what the grouping used to.

`q` matches the event **title**, which is where the useful nouns are — an artist, a library, the
scope that narrowed a run. It compares `LOWER(title)` against a lowercased needle rather than
relying on `LIKE`'s collation, because SQLite folds ASCII case and Postgres does not, and the same
search finding different things per database is the kind of bug nobody reports.

**Facets** ride the response (`facets.type`, `facets.status`): how many events each filter option
would return, so a control can state its own result before it is pressed and disable itself when
there is nothing behind it. Two rules make the numbers mean something:

- **Each facet excludes its own filter**, so the type list stays a list of what you could switch to
  rather than collapsing to the one already chosen the moment you pick it.
- **`parent` is a scope, not a facet.** Narrowing to one cascade narrows what the chips count, the
  same way it narrows the feed.

Both annotations are filled by two grouped queries per page (`annotateFeed`), not a lookup per row:
the alternative is fifty queries to draw one screen.

**`drift_sync` is a read-only legacy type.** The Tag files verb recorded its events under that name
until the verbs were named apart, which made a Tag files run read as "Metadata sync" — the name of
the verb that was *split out* of it. New runs record `tag_files`; the old rows keep `drift_sync`
rather than being migrated, because a pre-split drift sync genuinely did both jobs and relabelling
it would misreport history. The Activity page renders both with the same stat grid.

`process_files` and `scan` are the two that *are* migrated (`events.MigrateLegacyTypes`, at startup):
each named exactly what its successor names — the walk was tagging, the old `scan` was a processing
run — so leaving them would have put two entries in the type filter for one kind of work.

- **`plex_refresh`** — one event per run wrapping `flushMediaServers`, summarising refreshes requested and
  failed (`albums_refreshed` / `albums_failed` / `failed_albums`). One per album would flood the feed
  when a run touches hundreds; one per run keeps it readable. Emitted only when a media server is linked
  and the run actually touched an album.
- **`health_check`** — the configured Lidarr/Plex connections, probed at startup and on a cron
  (`autotaggerr_health_cron_schedule`, default every five minutes). Recorded **only when a
  connection's health changes** (with a baseline on the first check per process): a frequent cadence
  otherwise buries the feed under identical "healthy" rows. `details.services` carries per-connection
  `healthy` + `error`. Lives in `health.Checker`, which holds the last-seen state to gate the write.
  A reachable connection can still carry a **warning** (`components.Advisor`): today, a Lidarr set to
  tag existing files (*All files* or *Sync*), which rewrites what Autotaggerr wrote. A warning never
  makes the check unhealthy; it appearing or clearing is a change like any other, and it rides
  `details.warnings`. The manager's **Test** button shows the same sentence. *For new downloads
  only* is the recommended Lidarr setting.

- **`lidarr_follow`** — a pass over a Lidarr manager's history that found files changing under
  some artists: one entity row per artist, `queued` or `skipped` with the reason. Recorded **only when
  there was something to follow**; see [Following Lidarr](#following-lidarr).

### Live progress

Long events carry live progress so the feed can draw a bar instead of an indefinite "running":
`Event.Total` / `Done` / `Phase` / `Current` (`current_item` column). They are written on a throttled
ticker by `events.StartProgress`, which **polls** a snapshot of the job's own counters every two
seconds — the per-item hot path never touches the database — and lands a final snapshot on `stop()`,
called before `Finish` so its `Save` keeps the values rather than racing them.

- **Processing runs** keep the live figures in lock-free atomics on the `process.Runner`, so the per-file callback
  (`WalkAndProcess`'s `onFile`) never contends on the status mutex across the worker pool. `Total` is
  every supported file, counted up front across all targets (`modules.CountSupportedFiles`, its own
  `counting` phase and its own activity); `Phase` moves through `counting` → `refresh` → `scanning` →
  `drift` → `plex` → `migrations` → `collection`; `Current` is the artist
  folder of the most recently started file — a liveness indicator, not a strict cursor under
  concurrency. `Status()` overlays the atomics onto the summary while a run is in flight, so `/process/status`
  and the event row agree.
- **Metadata passes** (`mb_mirror`, including the identity sweep) already tracked `Total`/`Done`/
  `Phase` in `mirror.Summary`; the same flusher mirrors them onto the event row through
  `mirror.Runner.Progress()`, so a sweep that runs for hours shows progress in the feed rather than
  only on `/mirror/status`.
- **`/process/status` reports whichever counters belong to the running job.** The atomics are written by
  processing runs alone, so `Status()` reads them for a processing job and calls `mirror.Runner.Progress()` for a
  refresh one — the same counters the refresh flushes onto its event, which is what stops the status
  banner and that event's row in the feed describing the same pass differently. Every job also clears
  the atomics as it starts (`resetProgress`, in the queue worker and in `RetagItems`), so a job that
  publishes no progress of its own is never drawn with the previous run's finished bar.
- The **Activity** feed polls while any event is running (not only during a run), shows the bar +
  phase + current + elapsed in the banner and inline on running rows; the **Dashboard** and **Artist**
  run widgets show the bar too.

#### The bar belongs to one phase

`Total`/`Done` on a processing run count **files**, and only the `scanning` phase moves them. The
other stages do real work in a different unit — `refresh` counts releases against the
MusicBrainz rate limit, `collection` re-derives the collection and mirrors the manager — while the
file counters sit wherever the walk left them. So the bar read `0 / 12000` for the minutes before
the walk and `12000 / 12000` for the minutes after it, and both were reported as a hang.

The counters are not wrong, they are *someone else's*. The UI therefore draws an
[indeterminate bar](style-guide.md#components) and drops the numbers whenever the running phase is
not the one the counters belong to; the phase label is the honest half and stays either way. One
shared predicate (`phaseDrivesProgress`, `webui/src/components/phases.ts`) decides, because four
surfaces draw these same counters. A metadata pass is unaffected — it counts entities and every one
of its phases advances them.

Worth knowing when reading a run's first minutes: `counting` is a phase and an activity of its own,
because sizing the bar means walking every root and `Total` is 0 for the whole of it. It used to run
inside `refresh`, so the first minutes of a cold run reported as a rate-limited metadata pass that
was not moving.

### An event declares its own counters

`Event.Stats` is a list of `models.EventStat` — `label`, `value`, a semantic `kind`, and an
optional `filter`. The emitter writes it; the UI renders whatever it finds.

This replaced a detail view that was one hardcoded branch per event type, reading the `Details`
keys it happened to know about and dumping raw JSON for anything else. That shape had two costs: a
new event type rendered as a blob until someone wrote it a branch (which is exactly what happened
to all seven stage types), and facts an emitter recorded but nobody wired up — which releases
changed, how many credits moved — stayed invisible indefinitely.

Three rules keep it honest:

- **`kind` is emphasis, not colour** (`muted` / `notable` / `bad`). An emitter naming a CSS variable
  would put the design system in the Go package least able to know about it. `bad` only renders as
  danger when the value is non-zero: a red `0` claims a problem that is not there.
- **`filter` names an `EventItem.Status`**, which is what turns the number into a chip over the
  detail list. A count is almost always read as a prelude to *show me which ones*, and these numbers
  used to sit above a list they had no relationship with. A stat with no rows behind it stays a
  plain figure — making a dead number look pressable is worse than leaving it alone.
- **A roll-up carries no filter.** The run's own counters span stages that do not share a unit, so
  there is no single list they select from; the run holds no detail rows at all. The stages are
  where a number becomes a control.

`Details` still holds everything, including what is not worth a counter, and the detail view keeps a
collapsed *Raw details* block over it — the stats are what an emitter chose to surface, and the
times those two differ is exactly when the difference is the bug.

**The summary line leads the detail view**, above the counters. Every emitter writes one; the
counters are what may be missing, because zero-valued stats are dropped and a stage can legitimately
be all zeroes — a refresh with nothing due checked nothing, fetched nothing and changed nothing.
Opening it used to show a blank panel, having thrown away the one sentence the feed row was already
stating.

### Warnings and skipped libraries

Two `Details` keys are rendered rather than left to *Raw details*, because both are about the run's
configuration rather than its files, and neither shows up in a counter:

- **`warnings`** (`models.EventDetailWarnings`) — something the run went ahead despite. The status
  stays `ok`, but the feed shows *Done, with warnings* instead of a green *Done*, and the modal leads
  with each one as an inline note above the counters. Two exist today: a library with no manager
  ([media-manager.md](media-manager.md#a-library-without-a-manager)), written by *Process* runs and
  disk-walking *Scan*s, and FLAC files left untagged because `metaflac` is missing
  ([tagging.md](tagging.md#engines)), written by every event that writes tags. `addWarnings` in
  `process/runner.go` appends, so one never replaces another.
- **`library_errors`** (`models.EventDetailLibraryErrors`) — libraries the run skipped entirely, such
  as one whose assigned manager is disabled or deleted. These fail the run. A *Process* run used to
  log the error and carry on, so a run that skipped a library looked like a clean run over the
  others.

### Per-file detail

Counters say twelve files changed; they never say *which* twelve. `models.EventItem` is one row per
interesting file within an event — path, outcome, tags written, error, and the field-level
`[]TagChange` (`field`, `old`, `new`) stored as JSON on the row.

- **A child table, not more `Details` JSON.** A large library produces tens of thousands of results;
  a single blob per run would be written and read whole, and would grow the event row without
  bound. Rows also let retention cascade — `events.Prune` deletes the detail of the events it drops,
  because nothing in the schema cascades and the capped events table would otherwise sit next to an
  `event_items` table that only grew.
- **Only changed and failed files get a row.** Recording the unchanged majority would multiply the
  table by the size of the library to say "nothing happened", which the counters already say.
- **Bounded per run** at `maxDetailItemsRecorded` (500). Entries past the limit are counted but not
  stored, and the event's `details.detail` block carries `changed_files` / `failed_files` /
  `recorded` / `limit` so the UI can say "showing 500 of 3120" instead of implying 500 was all of it.
- **Collected, not streamed.** `components.DetailCollector` is filled from the run's worker pool
  (mutex-guarded, like `AlbumRefreshSet`) and written in one batch by `events.AddItems` after the run
  — a run would otherwise interleave thousands of small inserts with the tag writes it is timing.
- **The diff comes from the writers.** `SetFlacTags` / `SetMP3Tags` already computed it to decide
  what to write and discarded it; they now return it, and it rides up through `SetFileTags` →
  `TagResolvedFile` → `ProcessFile`. FLAC records per key as each `metaflac` call succeeds; MP3
  derives it from the change set, because the ID3 tag is saved in one pass and there is no
  per-field success to report. That is also why an MP3's `tags_written` can exceed its change count —
  a changed `DISCNUMBER` rewrites its paired `DISCTOTAL`.
- `GET /events/:id` attaches the rows as `items`; the feed never loads them.

**A row says what it describes.** `EventItem.Kind` is `""` (a file), `entity` (an MBID) or `album`
(a Plex refresh target), because they render as different things and two of them would otherwise
lie: a file row reports how many tags were written to it, and a release did not have tags written
*to it* — "0 tags written" beside a release MBID reads as a claim about the user's audio. That is
not hypothetical: the run's own release rows were written without the kind for a while, so a tagging
activity listed ten or twenty `<mbid> 0 tags written` lines and nothing else. Making it a field on
the row rather than a component boundary is what lets one list render an event that carries several
kinds, grouped by `Phase`.

`Phase` is what keeps a tagging activity's two halves apart — `""` for a file the walk found changed
on disk, `drift` for one rewritten because its release changed upstream, `refresh` for the release
rows themselves — so one event's detail list reads as sections rather than as an interleaving.

**A run in an outage says so.** `DetailCollector` counts the failures wrapped in
`modules.ErrTransient` (MusicBrainz unreachable, throttled, 5xx) apart from the rest, through
`Adopt` and past the row limit. The tagging activity then reads `300 errors (298 will retry)` with
a muted *Will retry* counter beside *Failed* (`details.errors_transient`), rather than a red 300 that
reads as a library full of broken files.

The UI renders a file's changes with the same old → new diff language as the file-tags view
(`.diff` / `.diffrow`), so it is learned once. Each file is a `.filegroup`: the path, its outcome
and its tag count stay visible and the fields under it collapse, open by default only while the
activity holds ten or fewer changed files (`EXPANDED_FILE_LIMIT`). A handful of diffs is what the
modal was opened to read; fifty is a wall to scroll past on the way to anything else.

### What failed, asked of files

The Activity feed answers *what failed?* about runs; the same question about **files** is the Items
page, and it reads the three columns `recordItem` writes on every attempt — `error`,
`last_error_at` and `last_error_transient` (see
[collection.md](collection.md#the-disk-view-counts-files-not-successes) for why they are kept apart
from identity). `GET /library-items` takes `transient=true|false` beside `status`, and the status
filter splits along it:

| Filter | Query | What it is |
|---|---|---|
| Error · needs a look | `status=error&transient=false` | a failure that will not clear by itself |
| Error · will retry | `status=error&transient=true` | MusicBrainz was down or throttled; the next run retries it |
| Unmatched · waiting | `status=unmatched&transient=true` | the manager missed a file it knew, once — held in the collection until the next attempt ([collection.md](collection.md#the-disk-view-counts-files-not-successes)) |
| Pin needs review | `pin_held=true` | a hand-picked identity whose audio changed ([attach.md](attach.md#a-pin-belongs-to-the-audio-not-the-path)) |

A failed row prints its error and when it happened under the path, one line, in `--danger-text` for
a lasting failure and muted for one that will retry; a transient row's pill says *Will retry* or
*Unmatched · waiting* instead of *Error* / *Unmatched*.

**The dashboard counts all four.** `GET /health` carries `attention` — `errors`, `retrying`,
`pins_held`, `unmatched_wait` — and the Overview shows a *Needs attention* card with one line per
non-zero figure, each linking to its Items filter (`/items?status=…`). The card is absent when
everything is zero, for the reason zero-valued counters are dropped everywhere else. A held pin is
the one that most needed it: nothing retries a hold, and the run that made it lists it once, so it
was otherwise visible only to someone who thought to open that filter.

#### An identifier is not a subject

A metadata pass records outcomes against MBIDs because that is what it read, and a page of forty
UUIDs that returned 404 says something is wrong and nothing about what. Three things close that gap,
all of them on the entity row:

- **What kind of identifier it is**, from `related.kind` where the collection resolved the row and
  from the pass's `Phase` where it could not — which is the 404 case, so the inference is the half
  that matters. The label doubles as the link to musicbrainz.org, because a 404 is answered by
  looking at MusicBrainz and retyping a UUID into a search box is the step worth removing. It uses
  MusicBrainz's vocabulary (*release*, *release group*) rather than the collection's (*edition*,
  *album*): the row reports what MusicBrainz said about a MusicBrainz identifier, and translating
  the type would make the label disagree with the page it opens.
- **What Autotaggerr calls it.** `events.ResolveRefs` batch-fills `EventItem.Related` on
  `GET /events/:id` — four queries for a whole event, against the three collection tables and a
  grouped count over `library_items`. **Resolved, never stored**: the row says what happened
  upstream at the time, `Related` says what the collection holds *now*, and freezing one against
  the other would report a file moved a week later as the state during a run that predates it.
  A row with files and no name is not a gap but the finding — an identifier the library depends on
  that the collection cannot name.
- **Which files depend on it**, lazily. The file count is the control (a count is read as a prelude
  to *show me which ones*), and `GET /mb/:mbid/files` answers for any of the three kinds — files
  hang off releases, so an artist or release-group resolves through the collection's editions
  first. The count beside the row takes the same route (`ResolveRefs` groups by the editions'
  release-group and artist), so it agrees with the list behind it; it used to count releases only,
  and every album and artist row — the Scan's own *added* rows among them — read "no files on disk". Per row rather than up front, because an event holds hundreds of identifiers and only the
  one being looked at is worth its paths. An MBID nothing points at returns an empty list, not a
  404: "nothing points at it" is the answer.

**The outcomes explain themselves.** `ENTITY_OUTCOMES` carries a sentence per outcome, rendered as a
legend under the detail list and only for the outcomes present — the same rule that drops
zero-valued counters. It exists for *Changed upstream*, which reads as *a particular edit was made*
when what it records is that the re-fetched payload no longer matches the cached copy. There is no
field-level comparison anywhere in the refresh, so the note says so rather than letting the label
imply one.

## Caching and rate limits

- The **MusicBrainz release cache lives in the DB** (`musicbrainz_release_caches`), write-through on
  fetch, with a one-time import from the legacy JSON file at startup.
- Cache expiry is **jittered 7–14 days** so entries fetched together in one run do not all expire
  at once.
- The **Lidarr and Plex caches live in the DB** too (`provider_cache`, one source per endpoint),
  loaded into memory at startup and written through as they are populated. They used to be JSON
  files flushed in batches from inside a run; with no shutdown handler, anything cached outside one
  was lost on restart. Nothing is marked dirty and nothing is flushed any more — see
  [mirror.md](mirror.md#the-provider-cache).
- **Concurrent fetches of the same release are coalesced.** The cache is only written once a fetch
  completes, so several workers starting on tracks of the same album all miss it and would each
  issue the same request — every one of them serialized behind the global limiter. An album's tracks
  are adjacent in walk order, so this was the common case, not a rare one:
  `GetMusicBrainzRelease` now keeps an in-flight map keyed by release MBID, and the first caller
  fetches while the rest wait on its result. A failed fetch is not cached, so the next call retries.
- All MusicBrainz calls go through `RateLimit()` (default 1 req/s, global). Respect it when adding
  new ones. AcoustID has its own, separate limiter.
- The rate is **read from the MusicBrainz data source in use** (its `rate_limit`) by
  `components.ApplyMusicBrainzSource`, applied at startup and again when a MusicBrainz source is
  created, edited or deleted (no restart needed), together with its base URL and contact — see
  [media-manager.md](media-manager.md#musicbrainz-is-one-client). A non-positive value means the
  default 1 req/s rather than "unlimited", so a blank config cannot remove the throttle. Raising it above ~1 req/s is only appropriate against a
  local MusicBrainz mirror — the public service will start returning 503s.
- Every run reports what its lookups cost upstream, as `mb_lookups` on the `process` event and in the
  log: served from cache, coalesced onto another goroutine's fetch, or actually fetched. Only the
  last of those pays the limiter, which is what makes a cold-vs-warm comparison meaningful.
- `FindTrackFileByPath` is cached per artist rather than refetching an artist's whole track-file
  list per track.
- **Every Lidarr cache key names its Lidarr** (`LidarrClient.cacheKey`: base URL + Lidarr ID). The
  caches are process-wide and Lidarr's IDs are only unique within one instance, so with two Lidarr
  managers artist 12 in one used to be answered with the other's artist 12 — its track files, its
  edition — and the artist lookup scanned every instance's cached artists. Two managers pointing at
  the same Lidarr share a scope, which is right. Rows from before the change are dropped once
  (`scope_lidarr_cache`).
- **A miss against the Lidarr cache is asked again, once, uncached** — see
  [A cached miss is not Lidarr saying no](#a-cached-miss-is-not-lidarr-saying-no).

### A cached miss is not Lidarr saying no

The four Lidarr caches (artists, an artist's trackfiles, an album's tracks, an album's edition) are an
hour long and refer to each other by Lidarr's own IDs. An upgrade changes those IDs: Lidarr deletes
the old file and imports the new one under a new trackfile ID, often at a new path (MP3 → FLAC
changes the extension). Until the caches expired the new file was either absent from the cached
trackfile list, or found in a freshly expired-and-refetched one under an ID the still-cached track
list had never heard of. Either way it went `unmatched` — and under a manager that drops its album
from the disk view, which is the mismatch the collection then reported.

`ResolveMetadataDetailsFromLidarr` therefore treats a miss as a question about the cache before it
treats it as Lidarr's answer. When a file is not accounted for and any entry the resolution leaned on
was fetched more than `lidarrRecheckAfter` (two minutes) ago, those stale entries — and only those —
are dropped and the file is resolved again (`lidarrDropCachedBefore`). Up to twice, because the second
can only be learned from the first: a file missing from a stale trackfile list names no album, and
once the fresh list finds it, the album it names may still have a stale track list.

The floor is what keeps this cheap. A file Lidarr really does not know about misses on every pass;
without the floor, a folder of them would re-download the artist's trackfile list once per file. With
it, one refetch makes the entries fresh and every further miss in the window is believed.

What it cannot catch by itself is a cache that is stale **and consistent**: a same-path upgrade where
all four entries still describe the old file, so they agree with each other and nothing misses. That
case resolved cleanly to the old identity, and after the tag write the file matched the index, so
`shouldSkip` never looked at it again.

So a file whose bytes the index has not seen — not indexed yet, or a different size or modification
second than recorded (`components.bytesChanged`) — is resolved **fresh**: through
`LidarrManager.CorrelateFresh` and `ResolveMetadataDetailsFromLidarrFresh`, which recheck a *hit*
against stale entries as well as a miss. Our own tag writes are recorded straight after they happen,
so they never count as a change; what does is a file something else put there, which is exactly the
file a cached answer may not describe. The two-minute floor still bounds it to one refetch per artist
per window, however many of their files changed. Following Lidarr's history (below) drops the
artist's caches as well, sooner.

## Following Lidarr

Lidarr changes files on its own schedule, and the repair used to be manual: a scoped Lidarr sync with
the cache dropped, a disk-walking Scan, and then a Process to actually tag what they found. Lidarr
already records every one of those changes in its history, so `process.Runner.FollowLidarr` reads it
on a schedule (`autotaggerr_lidarr_follow_cron_schedule`, every ten minutes by default; off with
`autotaggerr_lidarr_follow_disabled`) and does that repair with the verb that also tags:

1. **Read** each enabled Lidarr manager's `/api/v1/history/since` from its cursor
   (`Manager.LidarrHistoryCursor`), with `includeArtist` so a record names a MusicBrainz artist.
2. **Keep** the records that move files — `trackFileImported`, `trackFileDeleted`, `trackFileRenamed`,
   `downloadImported`, `artistFolderImported` — and are older than `lidarrFollowSettle` (two minutes).
   An upgrade is several records over a minute or two; processing the artist halfway through would
   see half an album. `trackFileRetagged` is left out on purpose: Lidarr wrote tags, nothing moved,
   and following it would loop with a Lidarr that writes tags.
3. **Per artist named**, drop their cached Lidarr answers (`LidarrClient.InvalidateArtistCaches`, with the
   albums the records named) and queue a Process over their folders (`followScope` → `Run`, deduped
   on the artist like the button). The folders are **both** answers, merged (`mergeArtistTargets`
   drops a folder already covered in the same library): every folder the collection knows the
   artist's files in, and the artist's folder **on disk by folder name** — the last segment of
   Lidarr's path for them — under each enabled library assigned to this manager. The second is the
   only answer for an artist new to Lidarr or with nothing indexed yet, which is every artist's first
   import; it is also what the first misses with several libraries, since an artist held in a native
   library whose new album Lidarr imports into its own has no indexed file there yet. Asking the
   collection first and the disk only when it had nothing walked the native folder and left the
   import to the next full run. Only the name is comparable, since Lidarr's path sits under its own root — and it
   is split on either separator (`utilities.BaseOfPathAny`), because a Windows-hosted Lidarr reports
   `D:\Music\Artist` to an Autotaggerr on Linux, where `filepath` sees one segment. The
   Process over that folder is what brings them into the collection. An artist found nowhere is
   reported as `skipped` and left to the scheduled run, which now reads them fresh.
4. **Advance** the cursor to the end of the window — not to "now", so the unsettled records are the
   start of the next window.

It is **not a queued job**. It is a few requests and a few rows, and behind an hours-long run it would
only learn of changes later; the Process it starts goes on the queue like any other. A `followMu`
`TryLock` skips a tick that overlaps the previous one, and since the cursor moves only when a pass
completes, the next tick covers the same window. Nor does it break
[the no-cascade rule](#the-four-verbs-and-why-none-of-them-cascades): it is a schedule queuing a
Process, as the weekly schedule does, and nothing a user pressed does more than its label says.

Three choices worth knowing:

- **The cursor is the follower's alone.** Saving a manager omits the column, so an edit made while a
  pass runs cannot write the old cursor back over it.
- **The first pass starts from now.** A manager with no cursor gets one and nothing else — replaying
  Lidarr's whole history would queue a run for every artist it ever touched. The cursor is persisted
  so that what Lidarr upgraded while Autotaggerr was down is still caught up on.
- **A failed read records nothing** and leaves the cursor alone. The health check already reports an
  unreachable Lidarr; another row every ten minutes would bury the feed.
- **Polling, not a webhook.** It needs nothing configured on Lidarr's side and works when Lidarr cannot
  reach Autotaggerr. A webhook would only change who notices first; the history is the same.

The window is compared against Lidarr's own timestamps, so a clock skew between the hosts larger
than the settle window could let a record land behind the cursor. The settle window absorbs ordinary
drift; it is not designed for hosts minutes apart.

## Concurrency

Processing runs walk files with a bounded worker pool
(`autotaggerr_process_concurrency`, default 4; `1` = serial). Caches, the album-refresh collector
and the run counters are all concurrency-safe. The MusicBrainz limiter is global, so a cold-cache
run is floored at roughly one *distinct release* per second no matter how many workers run —
concurrency mainly helps the warm-cache steady state, which is subprocess- and disk-bound. Fetch
coalescing (above) is what makes that floor "per release" rather than "per release, times the number
of workers that happened to start on the same album".

That floor only binds on a *cold* cache. Measured against a large personal library, a full run went
from ~7 hours to ~14 minutes once the release cache was warm — the steady state is subprocess- and
disk-bound, not rate-limited, which is what the worker pool and fetch coalescing are for. A cold
first run is still paced by MusicBrainz, and a local mirror is the only way around that.

## The job queue

Every background verb the runner exposes — `RunAll` / `RunLibrary` / `RunArtist` (processing),
`RetagAll` / `RetagLibrary` / `RetagArtist` (re-tags), `SyncDrift` / `VerifyIdentities` / `RefreshArtist` /
`RefreshLibrary` (metadata refreshes) — is now an **enqueue**, not an inline run. A single worker
goroutine (`process/queue.go`, started in `NewRunner`) drains the queue one job at a time, holding
`jobMu` for the whole of each. This replaced the old "atomic CAS that dropped overlapping runs",
which is what left a user's second run silently vanishing and, after a crash, events stuck at
`running` forever (the latter is also swept on startup — see [reconciliation](#restart-reconciliation)).

- **Dedup.** Enqueuing a `key` already running or pending is a no-op, so a restart storm or a
  double-click cannot stack redundant runs. Keys are per-scope: `process_all`, `process_library:<id>`,
  `process_artist:<mbid>`, `retag_all`, `refresh_all`, and so on.
- **Priority.** File-writing jobs (processing, re-tags) slot ahead of pending metadata jobs, so a run a
  user asked for is not stuck behind a hours-long refresh — but a job already *running* is never
  preempted. Cancelling a running metadata pass (`POST /mirror/cancel`) is the way to jump it.
- **Serialisation replaces the yield.** Because nothing overlaps any more, the metadata runner drops
  its old cooperative "yield to file work" dance (`mirror.NewRunner` is now wired with a nil
  `yieldTo`). That also removes a latent self-deadlock: a run's own inline refresh used to wait on
  the running flag the run itself held.
- **Interactive re-tags stay synchronous.** `RetagItems` (the attach flow) must return per-file
  results to its HTTP caller, so it is not queued; it `TryLock`s `jobMu` and refuses immediately if a
  background job holds it, rather than blocking the request behind a job that could run for hours.
  Synchronous does not mean invisible: it records a `tag_files` event of its own like every other
  path that writes to a file (see [below](#an-interactive-re-tag-is-its-own-run)).
- **API.** Trigger endpoints no longer 409 on "already running" — they enqueue and return `202`
  (`processing queued`, etc.). The remaining 409s are "nothing to process / no indexed files" refusals, which
  are unchanged. `Status()` carries `current_job` and `queue`, which the Activity page renders as a
  live banner plus a pending list.

Within a single run, files are still processed by a bounded worker pool
(`autotaggerr_process_concurrency`); the queue serialises *jobs*, the pool parallelises *files inside
a job*.

## Stopping on purpose

`main.shutdown` waits on `SIGINT`/`SIGTERM` and then stops the process in an order chosen so that
stopping means something:

1. **`settings.Runtime.Stop`** cancels every cron task, so nothing new fires into a process that is
   leaving.
2. **`http.Server.Shutdown`** stops accepting requests and waits for the ones in flight — which
   includes the synchronous re-tags (`RetagItems`), the only file writes that happen outside the
   queue.
3. **`process.Runner.Shutdown`** stops the queue, asks the job already executing to stop, and waits
   for it.

The third step is deliberately *not* `Wait`. Draining the whole queue would hold the process open
for however long a full scan queued behind the current job takes; the pending jobs have started
nothing, hold no event, and every verb here is re-runnable, so they are dropped and logged. Only the
running job is given time — it has written files and opened an event. From `stopping` onward the
queue refuses new work rather than accepting it to drop it seconds later.

### Stopping a job

Every job runs under its own context, created by the worker and cancelled by
`Runner.CancelCurrent` — the **Stop** button beside a running job on the run bar and the Activity
banner (`POST /process/cancel`, 409 when nothing runs) — and by `Shutdown`, which no longer waits
out the grace period on a job that could stop. The long loops check it **between files, never during
one**: a tag write is the unit that must not be cut in half, so the files in flight finish and no new
one starts.

- **Process** stops its walk (`WalkAndProcessContext` returns the context's error), skips the
  drift re-tag and everything after the rebuild that calls out to a manager or rewrites identities
  (repair, migrations, sync), and still rebuilds the collection — a database pass that keeps it in
  step with what the walk reached. It prunes **nothing** for a library whose walk was stopped: an
  unfinished walk proves nothing about what is gone.
- **Tag files** stops between files.
- **A disk-walking Scan** stops between lookups and skips the Scan stage after it, whose prune would
  delete rows the walk had not reached to carry.
- **A metadata refresh** run as a queued job is the mirror pass, which already stopped on its
  context (`POST /mirror/cancel` does the same for a pass started there).

A stopped job finishes its event normally, prefixed *stopped early —* with `stopped: true` in its
details; nothing in it reads as a failure, because nothing failed. The queue behind it is untouched.
`Summary.Stopping` lets the button say *Stopping…* until the job has wound down. A job that still
outlasts `shutdownGrace` (30 seconds) — one file taking that long — is left to the process exiting
under it, which is the crash case the next boot repairs.

## Restart reconciliation

`events.ReconcileRunning` runs once at startup, before any schedule or auto-start fires, and marks
every event still in the `running` state as failed ("interrupted — the service restarted"). A running
event whose process is gone can never finish itself, so without this an interrupted run or sweep
shows as running in the feed forever. It is startup-only by contract: run later, it could not tell a
previous process's orphan from a job this process just began.

It remains the safety net for a kill or a crash. A graceful stop no longer needs it: the running job
finishes and closes its own event, and only a job that outran the grace period leaves an orphan.

**A run is closed by name.** Stages are separate rows
([above](#a-run-spawns-activities-each-one-is-a-row)), so a crashed run leaves
both the run and the stage that was in flight marked failed — and the run's own row knows only that
it was running. `ReconcileRunning` therefore reads the running stages first and gives each run a
summary naming its own: *"interrupted during Tagging — the service restarted while this was
running"*. Which stage a run died in is the difference between a crash worth investigating and a
long tag write that outran the grace period, and it is the one fact the run cannot record for
itself. The stage rows keep the plain summary, since each already carries its title; so does a run
that crashed between stages, which genuinely has nothing to name.

## Plex refresh

Changed albums are collected during a run, keyed by media server and album key, and each is sent to
the server it was found on afterwards. The servers are rows: none, one or several, linked per
library, each link in one section or every music section. This section is how the album is found **on Plex**;
Navidrome is asked for a scan instead. See [media-servers.md](media-servers.md).
A pass reads its library's links (`components.MediaServersForLibrary`) and carries one client per
link (`modules.MediaServerTargets`); an empty list refreshes nothing, so there is no nil client to check.

### Which album, in which section

The album is found **by the file, not by its title** (`ResolveAlbumForFile`). Title searches in the
library's sections (albums by the artist, then tracks) only nominate candidates; one is taken when
Plex lists *this file* among its tracks (`Media/Part@file`). The comparison is on the path below the
library root, by whole segments, ignoring case and separator style, so Plex may mount the library
somewhere else entirely — a Docker volume, a Windows share — with no path mapping configured. A file
no album holds is `ErrPlexAlbumNotFound`: Plex has not scanned it yet, or the library is not in Plex,
and either way there is nothing to refresh (Plex's own scan picks a new album up).

This replaced two faults. The section was always the *first* music section Plex listed, so a second
library in another section was refreshed in the wrong place or not at all. And an album was matched
by artist and title alone and cached by title, so a library Plex did not hold still triggered a
refresh of any same-named album Plex had, and two albums sharing a title shared one key. Searching
every section is therefore a safe default — the file check picks the album, so a wider search costs
requests, never correctness — and naming the section only saves those requests.

The answer is cached per **server, album folder and section scope** (`provider_cache`, source
`plex_album_keys`), keyed by a hash since a path can outrun the key column; the folder and title ride
in the payload. A found album is kept for **30 days** — it was checked against the file itself — and
"Plex does not hold this folder" for an hour, since Plex's own scan changes it and nothing says when;
so an album missing from Plex costs one lookup rather than one per track. A refresh Plex refuses drops
every folder resolved to that album on that server (`InvalidatePlexAlbum`), so a key Plex merged or
deleted is looked up again on the next run rather than refreshed forever.

### Links into Plex

The album page links to the album in Plex, once per library and linked server holding its files
(`GET /artists/:mbid/release-groups/:rgid/media-servers`, which answers for Navidrome too). It is the same lookup (`PlexAlbumForFile`, by way
of `AlbumQueryForItem`, which reads the search names from the cached release the way tagging derives
them), so after a run that touched the album the answer is already cached; otherwise the request asks
Plex, which is why it is its own call and the page does not wait on it. Links go through
`app.plex.tv/desktop/#!/server/<machine id>/details?key=…`, which reaches the server from any
browser signed in to the account — the base URL Autotaggerr talks to is often internal. The machine
identifier comes from `/identity`, asked once per server per process. The library form offers each
server's sections through `GET /media-servers/:id/sections`, which reports a server that does not
answer in its body rather than failing, so *every section* can still be chosen.

One event per run, not per album, which would flood the feed — but **one detail row per album**
(`EventItemKindAlbum`), refreshed or failed with its reason. The stage used to report two numbers
over nothing, so *which albums?* — the only question a Plex refresh provokes — had no answer
anywhere in the app, and both of its counters were chips selecting an empty list. Rows are written
in sorted order so two runs over the same set read the same way rather than reshuffling with the
map's iteration order, and name their server once a run reached more than one. The rating keys
stay in `details.album_keys` (per server) rather than on the rows: a key is what you need when a
refresh went to the wrong album, which is what the raw-details escape hatch is for.

## Related

- [media-manager.md](media-manager.md) — the pipeline processing drives.
- [tagging.md](tagging.md) — what a "changed" file actually gets written.
