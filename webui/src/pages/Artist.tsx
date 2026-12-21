import { ShortfallBadge } from "../components/ShortfallBadge";
import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api, errMsg } from "../api";
import { useFetch } from "../hooks";
import { ArtistDetail, ArtistInfo, CollectionArtist, CollectionReleaseGroup, Library, Manager, QualityProfile, ScanStatus } from "../types";
import { ConfirmDialog, ErrorNote, Pill } from "../components/ui";
import { MBLink } from "../components/MBLink";
import { ExternalLinks } from "../components/ExternalLinks";
import { useToast } from "../toast";
import { SyncLidarrDialog } from "../components/SyncLidarrDialog";
import { RefreshMetadataDialog } from "../components/RefreshMetadataDialog";
import { RecorrelateDialog } from "../components/RecorrelateDialog";
import { OrganiseDialog } from "../components/OrganiseDialog";
import { ScanDialog } from "../components/ScanDialog";
import { Artwork, ArtistBackdrop } from "../components/Artwork";
import { CoverageBar, DiskMarker } from "../components/CoverageBar";
import { FollowFields, describeFollow } from "../components/FollowFields";
import { RunBar } from "../components/RunBar";
import { ItemsModal } from "../components/ItemsModal";
import {
  Browse,
  FilterChip,
  Pager,
  SortHeader,
  TableToolbar,
  matches,
  sortRows,
  useBrowse,
  usePaging,
} from "../components/browse";
import {
  AUTHORITY_LABEL,
  AUTHORITY_PILL,
  LibraryTabs,
  LibraryTags,
  editBlockedReason,
  editLibraryName,
  editLibraryParam,
  useLibraries,
} from "../components/Libraries";

function ManagedBy({ artist }: { artist: CollectionArtist }) {
  // Read in one library, the pill is that library's authority: the page is about
  // what happens there, and naming the artist-wide summary would contradict it.
  const viewed = artist.libraries?.find((l) => l.library_id === artist.view_library_id);
  if (viewed) return <Pill kind={AUTHORITY_PILL[viewed.authority]}>{AUTHORITY_LABEL[viewed.authority]}</Pill>;
  // Detached reads as its own state rather than plain "Native". Both mean Autotaggerr
  // decides, but only one of them is a decision *someone made* — and the artist's
  // files still sit in a managed library, which the plain label would deny.
  if (artist.manager_detached)
    return (
      <Pill kind="chg">
        <span title="Detached from its manager: Autotaggerr decides what is wanted for this artist, even though its files live in a managed library.">
          Native · detached
        </span>
      </Pill>
    );
  if (artist.managed_by === "lidarr") return <Pill kind="scan">Lidarr</Pill>;
  // Files in a Lidarr library and a native one: two authorities, one per library,
  // so two pills. The meta line beside them says which library is whose.
  if (artist.managed_by === "mixed")
    return (
      <>
        <Pill kind="scan">Lidarr</Pill>
        <Pill kind="chg">Native</Pill>
      </>
    );
  if (artist.managed_by === "autotaggerr") return <Pill kind="chg">Native</Pill>;
  return (
    <Pill kind="off">
      <span title="This artist's library has no resolvable manager — reassign one on the Libraries page">Unknown</span>
    </Pill>
  );
}

/** How a disk-vs-catalog disagreement reads. The disk count is the one to trust. */
/**
 * What an owned album's copies are, by its quality profile: "MP3-320 → FLAC" when it
 * wants an upgrade (held → good enough), the quality alone otherwise. Nothing when no
 * profile applies or nothing was measured — never a guess.
 */
function QualityLabel({ g }: { g: CollectionReleaseGroup }) {
  const q = g.quality;
  if (!q?.known) return null;
  if (g.upgrade_wanted) {
    return (
      <span className="mono" style={{ fontSize: 11, color: "var(--accent-text)" }}
        title={`Upgrade: the best edition held is ${q.lowest_name} at its lowest, and ${q.profile} is satisfied by ${q.cutoff_name}`}>
        ↑ {q.lowest_name} → {q.cutoff_name}
      </span>
    );
  }
  const why = q.cutoff_met
    ? `Meets ${q.profile} (good enough at ${q.cutoff_name})`
    : q.upgrade_allowed
      ? `Below ${q.profile}'s ${q.cutoff_name}, but not wanted, so no upgrade is asked for`
      : `Below ${q.profile}'s ${q.cutoff_name}; the profile asks for no upgrades`;
  return (
    <span className="mono dim" style={{ fontSize: 11 }} title={why}>{q.lowest_name}</span>
  );
}

function discrepancyNote(g: CollectionReleaseGroup, manager: string): { label: string; title: string } | null {
  const cat = `${g.catalog_owned_tracks}/${g.catalog_total_tracks}`;
  // Checked first: when no edition is selected, the counts below describe an edition
  // nobody chose, so reading them as "the manager is out of date" sends the user to
  // rescan something that will report the same numbers again.
  if (g.discrepancy === "no_edition")
    return {
      label: `no edition in ${manager}`,
      title:
        `${manager} has no edition selected for this album, so its ${cat} count describes an edition nobody chose ` +
        `(${g.owned_tracks} tracks are on disk). Pick a release for this album in ${manager} — until then its files cannot be matched.`,
    };
  if (g.discrepancy === "stale_catalog")
    return {
      label: `${manager} ${cat}`,
      title: `${manager} reports ${cat} files, but ${g.owned_tracks} are on disk. ${manager} probably needs a rescan.`,
    };
  if (g.discrepancy === "not_indexed")
    return {
      label: `${manager} ${cat}`,
      title: `${manager} reports ${cat} files, but only ${g.owned_tracks} are indexed here — they may sit outside your configured libraries, or have not been scanned yet.`,
    };
  if (g.discrepancy === "unmapped")
    return {
      label: `not in ${manager}`,
      title: `These files are on disk but ${manager} has no matching album, so it is not tracking them.`,
    };
  return null;
}

/**
 * The catalog sections. A discography is not one list — an artist with six albums
 * and ninety singles reads as ninety-six identical rows unless the type is used for
 * what it is: structure.
 *
 * Anything carrying a secondary type (live, compilation, remix, soundtrack) lands
 * in "Other" rather than under Albums. That matches what following already means
 * by an album, and it keeps a reissue-heavy catalogue from burying the six records
 * a person actually thinks of as the discography.
 */
type Category = "album" | "ep" | "single" | "other";

const CATEGORIES: { id: Category; label: string; hint: string }[] = [
  { id: "album", label: "Albums", hint: "Studio albums" },
  { id: "ep", label: "EPs", hint: "EPs" },
  { id: "single", label: "Singles", hint: "Singles" },
  { id: "other", label: "Other", hint: "Live albums, compilations, remixes, soundtracks and broadcasts" },
];

/**
 * Sections that start closed: numerous, and rarely what you opened the page for. The
 * `more-` ones are the same categories under *More from MusicBrainz*.
 */
const CLOSED_BY_DEFAULT = "single,other,more-single,more-other";

/**
 * Whether an album is one the user has or manages — owned, held in a library, or
 * wanted — rather than the rest of the MusicBrainz discography. The server says so
 * (`tracked`); the fallback covers a payload from before the field existed.
 */
const isTracked = (g: CollectionReleaseGroup) => g.tracked ?? (g.owned || g.wanted);

/** Why an artist is managed, as the header says it. */
const MANAGED_REASON: Record<string, string> = {
  added: "you manage them",
  manual: "added by hand",
  followed: "followed",
  wanted: "something of theirs is wanted",
  lidarr: "listed in Lidarr",
  album_artist: "you have an album of theirs",
  settings: "their settings were changed",
};

function category(g: CollectionReleaseGroup): Category {
  if ((g.secondary_types || "").trim() !== "") return "other";
  switch (g.primary_type) {
    case "Album":
      return "album";
    case "EP":
      return "ep";
    case "Single":
      return "single";
    default:
      return "other";
  }
}

const year = (g: CollectionReleaseGroup) => (g.first_release_date || "").slice(0, 4);

const SORT: Record<string, (g: CollectionReleaseGroup) => string | number> = {
  year: (g) => year(g),
  title: (g) => g.title,
  // Ordered by how complete it is, so "nearly there" and "nothing yet" separate.
  tracks: (g) => (g.total_tracks > 0 ? g.owned_tracks / g.total_tracks : -1),
};

type Filter = "all" | "disk" | "partial" | "wanted" | "missing" | "incomplete" | "unwanted" | "upgrade" | "mismatch";

export default function Artist() {
  const { mbid = "" } = useParams();
  const toast = useToast();
  const browse = useBrowse("year", "desc");
  const libraries = useLibraries();

  // The library the page is read in (see LibraryTabs). Authority is per library, so
  // this is not a row filter: it decides what is wanted, what is owned and whether
  // any of it can be edited, and both reads below take it.
  const viewLibrary = browse.flag("library");
  const inLibrary = viewLibrary ? `?library=${encodeURIComponent(viewLibrary)}` : "";

  const detail = useFetch<ArtistDetail>(() => api.get(`/artists/${mbid}${inLibrary}`), [mbid, inLibrary]);
  // Live MusicBrainz read: browsing a catalogue is not the same as wanting it, so
  // the discography is never persisted.
  const disco = useFetch<CollectionReleaseGroup[]>(() => api.get(`/artists/${mbid}/discography${inLibrary}`), [mbid, inLibrary]);
  // Its own request so the page never waits on a rate-limited external call for
  // decoration. Failure is silent: the header simply shows less.
  const info = useFetch<ArtistInfo>(() => api.get(`/artists/${mbid}/info`), [mbid]);

  const [busy, setBusy] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  // Which authority dialog is open, if any. One piece of state rather than two
  // booleans: detaching and reattaching are opposite answers to one question, and
  // both being open at once is not a state that should be representable.
  const [authorityAsk, setAuthorityAsk] = useState<"detach" | "reattach" | null>(null);
  const [recorrelateAsk, setRecorrelateAsk] = useState(false);
  const [organiseAsk, setOrganiseAsk] = useState(false);
  const [removeAsk, setRemoveAsk] = useState(false);
  const navigate = useNavigate();

  const artist = detail.data?.artist;
  const groups = disco.data ?? detail.data?.release_groups ?? [];

  const onDisk = groups.filter((g) => g.owned);
  const partial = onDisk.filter((g) => !g.complete);
  const missing = groups.filter((g) => g.wanted && !g.owned);

  // Lidarr governs some of this artist's files: what the Lidarr sync, re-correlate
  // and the missing-from-manager note act on, whichever library the page is read in.
  const isLidarr = artist?.managed_by === "lidarr" || artist?.managed_by === "mixed";
  // Albums picked for this artist, counted once each however many editions name them.
  const wantedCount = new Set((detail.data?.desires ?? []).map((d) => d.release_group_mb_id)).size;
  // Lidarr decides what this view shows as wanted: its own library, or the overview
  // of an artist it governs. A native library's view of the same artist is not.
  const viewAuthority = artist?.libraries?.find((l) => l.library_id === artist.view_library_id)?.authority;
  const lidarrView = viewAuthority ? viewAuthority === "lidarr" : isLidarr;
  const managerLabel = lidarrView ? "Lidarr" : "MusicBrainz";
  // Organise cannot move files Lidarr names: in a Lidarr library's view, or on the
  // overview of an artist whose every library is Lidarr's.
  const lidarrNamesFiles = viewLibrary ? viewAuthority === "lidarr" : artist?.managed_by === "lidarr";

  // Two conditions, both required, and they are not the same fact: this artist has to
  // be Lidarr's to answer for, *and* there has to be an enabled Lidarr to ask. A row
  // can still read "managed by Lidarr" after its manager was disabled or removed, and
  // the endpoint rejects that with a 400 — a button whose only outcome is an error
  // message is a button that should not be there. Same rule as the Collection page.
  const managers = useFetch<Manager[]>(() => api.get("/managers"));
  const lidarrCount = (managers.data ?? []).filter((m) => m.type === "lidarr" && m.enabled).length;
  // Read in a native library there is nothing for it to read; read in a Lidarr library
  // or the overview it reads every Lidarr, because what Lidarr holds of an artist is one
  // merged view across them all — narrowing it to one would drop the others' albums.
  const canSyncLidarr = isLidarr && lidarrCount > 0 && (!viewLibrary || viewAuthority === "lidarr");
  const [syncAsk, setSyncAsk] = useState(false);
  const [choosingRefresh, setChoosingRefresh] = useState(false);
  const [scanAsk, setScanAsk] = useState(false);

  const refresh = () => { detail.reload(); disco.reload(); };

  // The queued per-artist actions run on the same single-run guard as a full run, so
  // the global job status is what says whether they can be started — and polling it
  // is what turns a fire-and-forget POST into visible progress.
  const status = useFetch<ScanStatus>(() => api.get("/process/status"));
  const running = status.data?.running ?? false;

  useEffect(() => {
    if (!running) return;
    const t = setInterval(() => status.reload(), 3000);
    return () => clearInterval(t);
  }, [running, status.reload]);

  // Reload once a run finishes rather than on every poll: processing or re-tagging
  // changes the coverage and ownership this whole page is built from.
  const wasRunning = useRef(false);
  useEffect(() => {
    if (wasRunning.current && !running) refresh();
    wasRunning.current = running;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [running]);

  // Which reading of the refresh verb was chosen is an argument, never page state.
  const startRefresh = (force: boolean) => async () => {
    setChoosingRefresh(false);
    await action(
      `refresh${force ? "?force=true" : ""}`,
      force ? "Full metadata refresh started — cached copies ignored" : "Metadata refresh started",
    )();
  };

  const action = (path: string, started: string) => async () => {
    try {
      await api.post(`/artists/${mbid}/${path}`);
      toast("info", started);
      setTimeout(() => status.reload(), 300);
    } catch (e) {
      toast("err", errMsg(e));
    }
  };

  // Force re-correlate is a Process with the unchanged-file skip switched off, so it
  // queues and reports exactly like one — the confirm step is what makes it a separate
  // control rather than a checkbox on Process.
  const recorrelate = async () => {
    setBusy(true);
    try {
      await api.post(`/artists/${mbid}/recorrelate${inLibrary}`);
      toast("info", "Re-correlate started — see Activity");
      setRecorrelateAsk(false);
      setTimeout(() => status.reload(), 300);
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  // Not one of the four verbs: it reads Lidarr rather than the files, so it neither
  // queues on the job runner nor is disabled while one is running. It reports through
  // Activity like the collection-wide sync does.
  const syncLidarr = async (ignoreCache: boolean) => {
    try {
      await api.post(`/artists/${mbid}/sync-lidarr`, { ignore_cache: ignoreCache });
      toast("info", "Lidarr sync started — see Activity");
      setSyncAsk(false);
      setTimeout(refresh, 3000);
    } catch (e) {
      toast("err", errMsg(e));
    }
  };

  // Scan is the odd one of the four: it is a fast pass over this artist's already
  // indexed files, so it answers with what it found instead of queueing. Reporting
  // the counts is what makes pressing it feel like it did something. With the disk
  // walk ticked it is queued like the others instead, and reports through Activity.
  const scan = async (walkDisk: boolean) => {
    setScanAsk(false);
    try {
      if (walkDisk) {
        await api.post(`/artists/${mbid}/scan${inLibrary}`, { walk_disk: true });
        toast("info", "Scan with disk walk started — see Activity");
        setTimeout(() => status.reload(), 300);
        return;
      }
      const r = await api.post<{ owned_release_groups: number; files_removed: number }>(
        `/artists/${mbid}/scan`,
      );
      const removed = r.files_removed > 0 ? ` — ${r.files_removed} file(s) gone from disk` : "";
      toast("ok", `Scanned — ${r.owned_release_groups} album(s) on disk${removed}`);
      refresh();
    } catch (e) {
      toast("err", errMsg(e));
    }
  };

  const detach = async () => {
    setBusy(true);
    try {
      const r = await api.post<{ wants_kept: number; follow_cleared: boolean }>(`/artists/${mbid}/detach`);
      // The counts are the reassurance: the whole promise of detaching is that the
      // manager's decisions survive it, so the toast says how many did.
      const kept = r.wants_kept === 1 ? "1 want kept" : `${r.wants_kept} wants kept`;
      toast("info", r.follow_cleared ? `Detached — ${kept}, following switched off` : `Detached — ${kept}`);
      setAuthorityAsk(null);
      refresh();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  const reattach = async () => {
    setBusy(true);
    try {
      await api.del(`/artists/${mbid}/detach`);
      toast("info", "Reattached — the manager decides what is wanted again");
      setAuthorityAsk(null);
      refresh();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  // Managing is the user's answer to "is this one of my artists?", overriding the
  // rule the header reads. Stopping is refused while they are followed or hold a pick
  // (a 409 naming what to undo first), which the toast says.
  const setManaged = async (on: boolean) => {
    setBusy(true);
    try {
      if (on) await api.post(`/artists/${mbid}/manage`);
      else await api.del(`/artists/${mbid}/manage`);
      toast("ok", on ? "Now one of your artists" : "Moved to Other artists in your files");
      refresh();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  // Removing deletes the artist with their wants and the stored albums only they are
  // credited on. Offered only with nothing on disk — a file credits the artist, so the
  // next scan would bring them back — and the server refuses that case regardless.
  const removeArtist = async () => {
    setBusy(true);
    try {
      await api.del(`/artists/${mbid}`);
      toast("ok", `Removed ${artist?.name ?? "the artist"}`);
      navigate("/collection");
    } catch (e) {
      toast("err", errMsg(e));
      setBusy(false);
      setRemoveAsk(false);
    }
  };

  const updateFollow = async (body: Record<string, unknown>) => {
    setBusy(true);
    try {
      // Following says where it wants into: the library this view edits.
      await api.post(`/artists/${mbid}/follow`, { ...editLibraryParam(artist), ...body });
      refresh();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  const filter = (browse.flag("show") as Filter) || "all";
  const setFilter = (next: Filter) => browse.setFlag("show", next === "all" ? null : next);

  // The rows are already the viewed library's: ownership, wants and the follow are
  // read there server-side, so "Partial 2" in a library means two partial albums in
  // that library, and every album of the catalogue stays listed — what a library
  // lacks is half of what it is for.
  const scoped = groups;
  const viewLibraries = libraries.multi ? artist?.libraries ?? [] : [];
  // What the run bar's verbs act on, said where they are (docs/style-guide.md, "Library
  // view"): the viewed library, or every library holding the artist on the overview.
  // A single-library install has nothing to tell apart, so the bar just says Idle.
  // The confirm dialogs name the same scope: "Band in Sandbox" when narrowed.
  const viewLibraryName = viewLibraries.find((l) => l.library_id === viewLibrary)?.name;
  const actionScopeName = `${artist?.name ?? "this artist"}${viewLibrary && viewLibraryName ? ` in ${viewLibraryName}` : ""}`;
  const scopeLabel = (() => {
    if (!libraries.multi) return "Idle";
    if (viewLibrary) {
      const name = viewLibraries.find((l) => l.library_id === viewLibrary)?.name;
      return name ? `Acts on ${name}` : "Idle";
    }
    const held = viewLibraries.filter((l) => l.holds).map((l) => l.name);
    if (held.length === 0) return "Idle";
    if (held.length === 1) return `Acts on ${held[0]}`;
    return `Acts on all ${held.length} libraries: ${held.join(", ")}`;
  })();
  // Who decides where, for the overview's meta line: "Lidarr in Music 2 · Native in
  // Music 3". Only libraries holding something — an empty native library is a tab,
  // not a fact about where the artist lives.
  const whereLabel = (() => {
    if (!libraries.multi || artist?.view_library_id) return "";
    const held = viewLibraries.filter((l) => l.holds);
    const byAuthority = new Map<string, string[]>();
    for (const l of held) byAuthority.set(l.authority, [...(byAuthority.get(l.authority) ?? []), l.name]);
    if (byAuthority.size <= 1) return held.length > 0 ? `In ${held.map((l) => l.name).join(", ")}` : "";
    return [...byAuthority]
      .map(([authority, names]) => `${AUTHORITY_LABEL[authority as keyof typeof AUTHORITY_LABEL]} in ${names.join(", ")}`)
      .join(" · ");
  })();
  const chipCounts = {
    disk: scoped.filter((g) => g.owned).length,
    partial: scoped.filter((g) => g.owned && !g.complete).length,
    wanted: scoped.filter((g) => g.wanted).length,
    // Missing is about the wants, not the album: a wanted edition of an album held in
    // another edition is missing (the server's shortfall, one rule everywhere).
    missing: scoped.filter((g) => g.shortfall === "missing").length,
    incomplete: scoped.filter((g) => g.shortfall === "partial").length,
    unwanted: scoped.filter((g) => g.owned && !g.wanted).length,
    upgrade: scoped.filter((g) => g.upgrade_wanted).length,
    mismatch: scoped.filter((g) => g.discrepancy !== "").length,
  };

  const shown = scoped.filter((g) => {
    if (!matches(browse.query, g.title, g.primary_type, g.secondary_types, year(g))) return false;
    switch (filter) {
      case "disk": return g.owned;
      case "partial": return g.owned && !g.complete;
      case "wanted": return g.wanted;
      case "missing": return g.shortfall === "missing";
      case "incomplete": return g.shortfall === "partial";
      case "unwanted": return g.owned && !g.wanted;
      case "upgrade": return g.upgrade_wanted;
      case "mismatch": return g.discrepancy !== "";
      default: return true;
    }
  });

  // Closed sections live in the URL like the rest of the browsing state. "-" means
  // "every section closed", which an empty string cannot express — it would read as
  // "unset" and spring the defaults back open.
  const closedRaw = browse.flag("closed") ?? CLOSED_BY_DEFAULT;
  const closed = new Set(closedRaw === "-" ? [] : closedRaw.split(",").filter(Boolean));
  const toggleSection = (id: string) => {
    const next = new Set(closed);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    browse.setFlag("closed", next.size === 0 ? "-" : [...next].join(","));
  };

  // Two tiers, Lidarr-style: what you have or manage first, and the rest of the
  // discography under *More from MusicBrainz*, closed unless asked for — browsing a
  // catalogue is not the same as wanting it, and the rest is most of it. With nothing
  // in the first tier there is nothing to hide the rest behind.
  const trackedRows = shown.filter(isTracked);
  const moreRows = shown.filter((g) => !isTracked(g));
  const moreForced = trackedRows.length === 0;
  const moreOpen = moreForced || browse.flag("more") === "1";
  // The four categories over one tier's rows. The `more-` prefix keeps the second
  // tier's open/closed state and paging apart from the first's.
  const renderSections = (tierRows: CollectionReleaseGroup[], prefix: "" | "more-") =>
    CATEGORIES.map(({ id, label, hint }) => {
      const rows = sortRows(tierRows.filter((g) => category(g) === id), SORT[browse.sort] ?? SORT.year, browse.dir);
      if (rows.length === 0) return null;
      const key = prefix + id;
      return (
        <CatalogSection
          key={key}
          id={key}
          label={label}
          hint={hint}
          rows={rows}
          browseOnly={prefix === "more-"}
          closed={closed.has(key)}
          onToggle={() => toggleSection(key)}
          browse={browse}
          manager={managerLabel}
          managerGoverns={lidarrView}
          showLibraries={libraries.multi && !viewLibrary}
          artist={artist}
          artistMbid={mbid}
          onChanged={refresh}
        />
      );
    });

  // Both tiers' tables carry the same header, so each can be sorted from where it is read.
  const releaseHead = (
    <thead>
      <tr>
        <th style={{ width: 38 }}></th>
        <th style={{ width: 22 }}></th>
        <SortHeader browse={browse} sortKey="title">Release</SortHeader>
        <th>Type</th>
        <SortHeader browse={browse} sortKey="year" align="right" defaultDir="desc">Year</SortHeader>
        <SortHeader browse={browse} sortKey="tracks" align="right" defaultDir="desc">Tracks</SortHeader>
        <th>Wanted</th>
        <th style={{ textAlign: "right" }}>Actions</th>
      </tr>
    </thead>
  );

  if (detail.err) return <ErrorNote message={detail.err} />;

  const facts = info.data ?? undefined;
  // Against the artist's discography when it has been read — what they released in
  // the shape their follow takes in — not only what is stored, which for an artist
  // found in your files is just what you own. Never below what is owned or wanted.
  const catalogTotal = Math.max(artist?.catalogue_count ?? 0, onDisk.length + missing.length);
  const catalogueRead = !!artist?.catalogue_read_at;

  return (
    <div className="stack">
      <div>
        <Link to="/collection" className="dim mono" style={{ fontSize: 11 }}>← Collection</Link>
      </div>

      <div className="entity-head">
        <ArtistBackdrop mbid={mbid} />
        <Artwork entity="artist" mbid={mbid} name={artist?.name ?? "Artist"} px={96} size={500} className="artwork-lg" />
        <div className="entity-body">
          {/* Eyebrow: what kind of act, from where, active when. None of it is on
              disk — it is why the page opens with facts instead of a bare name. */}
          <div className="eyebrow">
            {[
              facts?.genres?.[0],
              facts?.type,
              facts?.area || facts?.country,
              lifeSpan(facts),
            ].filter(Boolean).join(" · ") || "Artist"}
          </div>
          <div className="entity-title">
            <h1>{artist?.name ?? "Artist"}</h1>
            {facts?.disambiguation && (
              <span className="muted" style={{ fontSize: 12 }}>({facts.disambiguation})</span>
            )}
          </div>

          <div className="entity-coverage">
            <CoverageBar
              total={catalogTotal}
              owned={onDisk.length - partial.length}
              partial={partial.length}
              label="Albums"
              width={220}
            />
            <span className="cov-label">
              {onDisk.length} of {catalogTotal || onDisk.length} on disk
              {!catalogueRead && <span className="dim" title="Its MusicBrainz discography is queued to be read; until then only what is stored is counted"> · discography not read yet</span>}
            </span>
          </div>

          <div className="entity-meta">
            {artist && <ManagedBy artist={artist} />}
            {artist?.origin === "manual" && (
              <span className="dim" style={{ fontSize: 11 }} title="Added by hand">added</span>
            )}
            {artist && (
              <>
                <span className="sep">·</span>
                {artist.managed ? (
                  <span className="dim" style={{ fontSize: 11 }} title="One of your artists: listed under Managed in the collection">
                    Managed · {MANAGED_REASON[artist.managed_reason ?? ""] ?? "yours"}
                  </span>
                ) : (
                  <span className="dim" style={{ fontSize: 11 }} title="Here because a file credits them, not because you chose them">
                    Not one of your artists · credited on {onDisk.length} {onDisk.length === 1 ? "album" : "albums"} you own
                  </span>
                )}
              </>
            )}
            {whereLabel && (
              <>
                <span className="sep">·</span>
                <span className="dim" style={{ fontSize: 11 }}>{whereLabel}</span>
              </>
            )}
            {(facts?.genres?.length ?? 0) > 1 && (
              <>
                <span className="sep">·</span>
                <span className="dim" style={{ fontSize: 11 }}>{facts?.genres?.slice(1).join(", ")}</span>
              </>
            )}
            <span className="sep">·</span>
            <MBLink entity="artist" mbid={mbid} />
            <ExternalLinks links={detail.data?.links} />
          </div>
        </div>

        {/* Following is state, not a command, and it stays on the page even when a
            manager owns the artist — where it renders frozen. Hiding it is what
            once left albums marked "auto" with nothing on the page to explain
            them. */}
        {artist && (
          <div className="entity-actions">
            {/* Why the controls beside this are frozen, stated rather than left to a
                tooltip. A disabled toggle whose cause is only in its title is state
                the page has but does not show — the same failure the "Following"
                label fixed for the toggle itself. It sits here, not only inside the
                Settings disclosure, because that disclosure starts closed. */}
            {!artist.managed && (
              <button
                className="btn btn-primary btn-sm"
                disabled={busy}
                title="Make this one of your artists: listed under Managed in the collection, their discography read, and shown in the Insights graph"
                onClick={() => setManaged(true)}
              >
                Manage
              </button>
            )}
            {!artist.follow_governs && (
              <Pill kind="off">{artist.edit_blocked === "choose_library" ? "Choose a library" : `Managed by ${managerLabel}`}</Pill>
            )}
            <button
              className={artist.following ? "btn btn-primary btn-sm" : "btn btn-secondary btn-sm"}
              aria-pressed={artist.following}
              disabled={busy || !artist.follow_governs}
              title={
                !artist.follow_governs
                  ? editBlockedReason(artist) ?? `${managerLabel} decides what is wanted for this artist.`
                  : artist.following
                    ? "Following. Click to stop."
                    : `Not following. Click to follow${editLibraryName(artist) ? ` in ${editLibraryName(artist)}` : ""}.`
              }
              onClick={() => updateFollow({ monitored: !artist.following })}
            >
              {busy ? "Syncing…" : artist.following ? "Following" : "Follow"}
            </button>
            <button
              className="btn btn-ghost btn-sm"
              aria-expanded={settingsOpen}
              onClick={() => setSettingsOpen((v) => !v)}
            >
              {settingsOpen ? "Hide settings" : "Settings"}
            </button>
            {/* Kept here rather than in the run bar below, and for a reason about the
                action rather than about Lidarr: the verbs down there queue a job and
                act on this artist's files, while this one only re-reads what the
                manager says and queues nothing — which is why it also stays available
                while a job runs. Same line the collection page draws by keeping it in
                the head. */}
            {canSyncLidarr && (
              <>
                <span className="sep">·</span>
                <button
                  className="btn btn-ghost btn-sm"
                  title={`Mirror what Lidarr says should exist for this artist — which albums it tracks, monitors, and how many files it has of each. Reads ${lidarrCount > 1 ? `all ${lidarrCount} Lidarrs, whichever library this page is read in: their albums are one merged view` : "Lidarr"}, not MusicBrainz; writes no files.`}
                  onClick={() => setSyncAsk(true)}
                >
                  {lidarrCount > 1 ? `Sync from ${lidarrCount} Lidarrs` : "Sync from Lidarr"}
                </button>
              </>
            )}
          </div>
        )}
      </div>

      <LibraryTabs
        libraries={viewLibraries}
        active={viewLibrary}
        onChoose={(id) => browse.setFlag("library", id)}
      />

      {artist?.manager_missing_at && artist.managed_by !== "autotaggerr" && (
        <MissingFromManagerNote artist={artist} manager={managerLabel} />
      )}

      {detail.data?.repair && (
        <RepairNote repair={detail.data.repair} mbid={mbid} onQueued={() => setTimeout(refresh, 300)} />
      )}

      {artist && settingsOpen && (
        <>
          <FollowSettings artist={artist} busy={busy} onChange={updateFollow} manager={managerLabel} />
          <QualitySettings artist={artist} libraries={libraries.list} onSaved={refresh} />
          {/* Authority sits under the follow settings because it is the question
              those settings depend on: they are frozen above until this is answered
              natively. Inside the disclosure, not the header — it is a decision you
              make once, and a permanently visible "Detach" beside Process and Tag files
              would read as an everyday command. */}
          <ManagerAuthority
            artist={artist}
            busy={busy}
            onDetach={() => setAuthorityAsk("detach")}
            onReattach={() => setAuthorityAsk("reattach")}
          />
          <ManagedSetting
            artist={artist}
            busy={busy}
            onSet={setManaged}
            onRemove={!viewLibrary && onDisk.length === 0 && !isLidarr ? () => setRemoveAsk(true) : undefined}
          />
        </>
      )}

      {/* The four verbs, scoped to this artist so none of them costs a collection-wide
          pass. Ordered cheapest first by what they touch: the database, then the files,
          then MusicBrainz, then the disk.

          None of them cascades into another. Each does exactly what its label says and
          stops, because two of the four rewrite the user's audio files and a button
          that quietly does more than it claims is the wrong place to be clever. Refresh
          metadata reports what changed upstream; acting on it is Tag files, or the next
          Process.

          They sit below the header rather than in it: they act on files and metadata,
          while the header's controls are this artist's *state* — who manages it, whether
          it is followed, what following means. Eight controls in one wrapping row made
          those two kinds of thing indistinguishable. */}
      <RunBar status={status.data} idle={scopeLabel} onStopped={() => status.reload()}>
        <button
          className="btn btn-ghost btn-sm"
          disabled={running}
          title="Re-derive this artist's albums from the files already indexed, dropping any that are no longer there — optionally walking their folders first to find moved and new files. No MusicBrainz, no file writes — press this when the albums shown here look out of date."
          onClick={() => setScanAsk(true)}
        >
          Scan
        </button>
        <button
          className="btn btn-ghost btn-sm"
          disabled={running}
          title="Rewrite the tags of this artist's indexed files from the metadata already known. Writes tags. No disk walk, no MusicBrainz lookups."
          onClick={action(`retag${inLibrary}`, "Tagging started")}
        >
          Tag files
        </button>
        <button
          className="btn btn-ghost btn-sm"
          disabled={running || lidarrNamesFiles}
          title={
            lidarrNamesFiles
              ? "Lidarr names these files — rename them in Lidarr."
              : "Move this artist's files to where their library's naming templates put them. Shows every move for review first; nothing moves until you confirm."
          }
          onClick={() => setOrganiseAsk(true)}
        >
          Organise
        </button>
        <button
          className="btn btn-ghost btn-sm"
          disabled={running}
          title="Re-read this artist from MusicBrainz — who they are, their discography, every edition and release. The same in every library, so it is never narrowed to one. Reads only: no files are written. If anything changed upstream it is reported, and Tag files (or the next Process) applies it."
          // The same verb as the collection's, so it opens the same dialog. Forcing is
          // offered here because one artist is minutes rather than hours — but it is
          // still a choice, never what the button means on its own.
          onClick={() => setChoosingRefresh(true)}
        >
          Refresh metadata
        </button>
        <button
          className="btn btn-primary btn-sm"
          disabled={running}
          title="Walk this artist's folders, resolve their metadata and write tags — the full pipeline, narrowed to this artist. Finds files that were added, moved or changed on disk. Writes tags."
          onClick={action(`process${inLibrary}`, "Processing started")}
        >
          Process
        </button>
        {/* A repair, not a routine verb, so it sits outside the four and carries
            danger colouring: it is Process with the unchanged-file skip switched off,
            which is the only thing that fixes files whose identity drifted without a
            byte changing on disk. Confirmed rather than immediate, because it rewrites
            tags and — under Lidarr — discards manual pins. */}
        <span className="sep">·</span>
        <button
          className="btn btn-ghost btn-sm"
          style={{ color: "var(--danger-text)" }}
          disabled={running}
          title="Ask the manager what every one of this artist's files is, ignoring both the cached answers and the unchanged-file skip, and rewrite the tags to match. This is the repair for files that disagree with the manager — an edition changed in Lidarr, or an album was re-imported — which an ordinary Process cannot fix because nothing on disk changed. Writes tags."
          onClick={() => setRecorrelateAsk(true)}
        >
          Re-correlate
        </button>
      </RunBar>

      {authorityAsk === "detach" && (
        <ConfirmDialog
          title="Detach this artist from its manager?"
          confirmLabel="Detach"
          busy={busy}
          onCancel={() => setAuthorityAsk(null)}
          onConfirm={detach}
          body={
            <>
              <p>
                Autotaggerr takes over deciding what is wanted for this artist. Nothing on disk
                changes, and nothing is removed from {managerLabel}.
              </p>
              <p>
                <strong>What {managerLabel} already decided is kept.</strong> Every album it monitors
                for this artist becomes your own want, on the same edition, so the list above reads
                the same afterwards — it just stops being {managerLabel}&apos;s to change.
              </p>
              <p>
                Following is switched off, so detaching cannot quietly start wanting the whole back
                catalogue. Turn it on above if you want that. {managerLabel} stops being asked about
                this artist at all, so its albums will no longer appear or disappear on their own.
              </p>
              <p className="dim">You can hand the artist back at any time.</p>
            </>
          }
        />
      )}

      {authorityAsk === "reattach" && (
        <ConfirmDialog
          title="Hand this artist back to its manager?"
          confirmLabel="Reattach"
          busy={busy}
          onCancel={() => setAuthorityAsk(null)}
          onConfirm={reattach}
          body={
            <>
              <p>
                Whatever manages this artist&apos;s libraries decides what is wanted for it again,
                and the follow settings above stop applying.
              </p>
              <p>
                The wants detaching kept stay yours — they are not handed back with the artist. The
                manager leaves those albums alone, because an album you have asked for explicitly is
                never something it overrides.
              </p>
            </>
          }
        />
      )}

      {scanAsk && (
        <ScanDialog
          scope={actionScopeName}
          onConfirm={scan}
          onCancel={() => setScanAsk(false)}
        />
      )}

      {choosingRefresh && (
        <RefreshMetadataDialog
          artist={artist?.name ?? "this artist"}
          onCancel={() => setChoosingRefresh(false)}
          onRefresh={startRefresh(false)}
          onForce={startRefresh(true)}
        />
      )}

      {syncAsk && (
        <SyncLidarrDialog
          scope={artist ? artist.name : "this artist"}
          oneArtist
          onConfirm={syncLidarr}
          onCancel={() => setSyncAsk(false)}
        />
      )}

      {removeAsk && artist && (
        <ConfirmDialog
          title={`Remove ${artist.name}?`}
          confirmLabel="Remove"
          danger
          busy={busy}
          onCancel={() => setRemoveAsk(false)}
          onConfirm={removeArtist}
          body={
            <>
              <p>
                Removes {artist.name} from the collection
                {wantedCount > 0 ? `, with ${wantedCount} pick${wantedCount === 1 ? "" : "s"}` : ""} and the albums
                stored for them. An album also credited to another artist stays with that artist.
              </p>
              <p className="dim">Nothing on disk is touched — there is nothing of theirs on disk. Add them again from search at any time.</p>
            </>
          }
        />
      )}

      {organiseAsk && (
        <OrganiseDialog
          scope={viewLibrary ? { artist_mb_id: mbid, library_id: viewLibrary } : { artist_mb_id: mbid }}
          title={artist?.name ?? "this artist"}
          onClose={() => setOrganiseAsk(false)}
        />
      )}

      {recorrelateAsk && (
        <RecorrelateDialog
          scope={actionScopeName}
          manager={managerLabel}
          // Only Lidarr-governed files lose their pins; the runner skips every other
          // manager type. Warning about it regardless would describe work that does
          // not happen here.
          discardsPins={isLidarr}
          busy={busy}
          onConfirm={recorrelate}
          onCancel={() => setRecorrelateAsk(false)}
        />
      )}

      <TableToolbar
        browse={browse}
        placeholder="Filter releases"
        showing={`${shown.length} of ${groups.length}`}
      >
        <FilterChip on={filter === "disk"} count={chipCounts.disk} label="On disk"
          title="Albums with at least one file on disk"
          onClick={() => setFilter(filter === "disk" ? "all" : "disk")} />
        <FilterChip on={filter === "partial"} count={chipCounts.partial} label="Partial" tone="warn"
          title="Albums where some tracks are missing from disk"
          onClick={() => setFilter(filter === "partial" ? "all" : "partial")} />
        <FilterChip on={filter === "wanted"} count={chipCounts.wanted} label="Wanted"
          title="Albums you asked for, whether or not you have them"
          onClick={() => setFilter(filter === "wanted" ? "all" : "wanted")} />
        <FilterChip on={filter === "missing"} count={chipCounts.missing} label="Missing"
          title="A want with nothing on disk: a wanted album, a wanted edition you do not hold, or wanted songs"
          onClick={() => setFilter(filter === "missing" ? "all" : "missing")} />
        <FilterChip on={filter === "incomplete"} count={chipCounts.incomplete} label="Incomplete" tone="warn"
          title="A want partly on disk: a wanted album or edition short of tracks, or some of the songs you asked for"
          onClick={() => setFilter(filter === "incomplete" ? "all" : "incomplete")} />
        <FilterChip on={filter === "unwanted"} count={chipCounts.unwanted} label="Unwanted"
          title="On disk, but not wanted — nothing will upgrade or complete these"
          onClick={() => setFilter(filter === "unwanted" ? "all" : "unwanted")} />
        <FilterChip on={filter === "upgrade"} count={chipCounts.upgrade} label="Upgrade"
          title="Wanted, and held below the quality profile's cutoff"
          onClick={() => setFilter(filter === "upgrade" ? "all" : "upgrade")} />
        <FilterChip on={filter === "mismatch"} count={chipCounts.mismatch} label="Mismatch" tone="warn"
          title="Disk and manager disagree about these albums"
          onClick={() => setFilter(filter === "mismatch" ? "all" : "mismatch")} />
      </TableToolbar>

      {disco.loading && <span className="dim" style={{ fontSize: 11 }}>Loading the catalogue from MusicBrainz…</span>}
      {disco.err && <span className="dim" style={{ fontSize: 11 }}>MusicBrainz unreachable — showing what is already known.</span>}

      {shown.length === 0 ? (
        <div className="card">
          <div className="dim" style={{ fontSize: 12 }}>
            {groups.length === 0 ? "Nothing to show yet." : "Nothing matches this filter."}
          </div>
        </div>
      ) : (
        <>
          {trackedRows.length > 0 && (
            <div className="tablewrap">
              {/* One table, one header, a tbody per section. Separate tables per section
                  would each size their own columns, so Year and Tracks would not line up
                  between Albums and Singles — and a column you cannot read down is not
                  worth having. */}
              <table className="data">
                {releaseHead}
                {renderSections(trackedRows, "")}
              </table>
            </div>
          )}
          {/* The second tier is its own card, not more sections in the table above.
              As peer tbodies its EPs and Singles read as siblings of yours, with
              nothing to say they sat under *More from MusicBrainz*; a container you
              can see the edges of says it. */}
          {moreRows.length > 0 && (
            <div className="tablewrap tier-card">
              <button
                type="button"
                className="tier-head"
                aria-expanded={moreOpen}
                disabled={moreForced}
                onClick={() => browse.setFlag("more", moreOpen ? null : "1")}
              >
                <span className="twisty">{moreOpen ? "▼" : "▶"}</span>
                <span className="tier-title">More from MusicBrainz</span>
                <span className="group-n">{moreRows.length}</span>
                <span className="tier-note">not in your collection — nothing here is owned or wanted. Browse it, and pick what you want.</span>
              </button>
              {moreOpen && (
                <table className="data">
                  {releaseHead}
                  {renderSections(moreRows, "more-")}
                </table>
              )}
            </div>
          )}
        </>
      )}
    </div>
  );
}

/** How many releases one section shows before it pages. */
const SECTION_PAGE_SIZE = 50;

/**
 * One category of the catalogue: its header, its rows, and its own paging.
 *
 * **Paged per section, not per table.** The sections are the structure — a discography
 * is not one list — so a single pager across all four would put a page boundary in the
 * middle of Singles and leave each header's count describing rows that are not there.
 * A prolific artist has a handful of albums and three hundred singles, and it is only
 * ever the one section that is long.
 *
 * Its own component so the paging arithmetic sits at a component's top level rather
 * than inside a `map`, and so a section that fits on one page renders no pager at all —
 * which is most of them, on most artists.
 */
function CatalogSection({
  id,
  label,
  hint,
  rows,
  browseOnly,
  closed,
  onToggle,
  browse,
  manager,
  managerGoverns,
  showLibraries,
  artist,
  artistMbid,
  onChanged,
}: {
  /** The category, prefixed `more-` under More from MusicBrainz. */
  id: string;
  label: string;
  hint: string;
  /** Already filtered and sorted: the section slices, it does not decide the order. */
  rows: CollectionReleaseGroup[];
  /** Under More from MusicBrainz: nothing is owned, so no coverage meter. */
  browseOnly?: boolean;
  closed: boolean;
  onToggle: () => void;
  browse: Browse;
  manager: string;
  managerGoverns: boolean;
  showLibraries: boolean;
  artist?: CollectionArtist;
  artistMbid: string;
  onChanged: () => void;
}) {
  // Keyed by category, so paging Singles does not move Albums — and so the page
  // survives in the URL like every other piece of browsing state.
  const paging = usePaging(browse, rows.length, SECTION_PAGE_SIZE, id);
  const page = rows.slice(paging.offset, paging.offset + paging.pageSize);
  const owned = rows.filter((g) => g.owned);

  return (
    <tbody>
      <tr className="group-row">
        <td colSpan={8}>
          <button type="button" className="group-head" aria-expanded={!closed} title={hint} onClick={onToggle}>
            <span className="twisty">{closed ? "▶" : "▼"}</span>
            {label}
            {/* The count is the section's, not the page's. The pager below states what
                is on screen; a header that counted only the slice would make the
                coverage meter beside it describe a different set. */}
            <span className="group-n">{rows.length}</span>
            {!browseOnly && (
              <span className="group-cov">
                <CoverageBar
                  total={rows.length}
                  owned={owned.filter((g) => g.complete).length}
                  partial={owned.filter((g) => !g.complete).length}
                  label={label}
                />
              </span>
            )}
          </button>
        </td>
      </tr>
      {!closed &&
        page.map((g) => (
          <ReleaseGroupRow
            key={g.mb_id}
            g={g}
            manager={manager}
            managerGoverns={managerGoverns}
            showLibraries={showLibraries}
            artist={artist}
            artistMbid={artistMbid}
            onChanged={onChanged}
          />
        ))}
      {!closed && paging.pageCount > 1 && (
        <tr className="group-foot">
          <td colSpan={8}>
            <Pager paging={paging} unit={label.toLowerCase()} compact />
          </td>
        </tr>
      )}
    </tbody>
  );
}

/** "1976–1996", "1976–", or nothing. A dash with no end date means still active. */
function lifeSpan(info?: ArtistInfo): string {
  if (!info?.begin) return "";
  const begin = info.begin.slice(0, 4);
  if (info.end) return `${begin}–${info.end.slice(0, 4)}`;
  return info.ended ? begin : `${begin}–`;
}

function ReleaseGroupRow({
  g,
  manager,
  managerGoverns,
  showLibraries,
  artist,
  artistMbid,
  onChanged,
}: {
  g: CollectionReleaseGroup;
  manager: string;
  /** Whether a manager still decides for this artist — see `stale` below. */
  managerGoverns: boolean;
  /** Name the libraries holding the album — only when there is more than one library. */
  showLibraries: boolean;
  /** The artist as this view reads it: where an edit goes, and why one cannot. */
  artist?: CollectionArtist;
  artistMbid: string;
  onChanged: () => void;
}) {
  const toast = useToast();
  const target = editLibraryParam(artist);
  const where = editLibraryName(artist);
  const [busy, setBusy] = useState(false);
  const [showItems, setShowItems] = useState(false);

  const partial = g.owned && !g.complete;
  const note = discrepancyNote(g, manager);
  const explicitlyWanted = g.wanted && g.wanted_source === "explicit";
  // A want the row cannot edit: it follows from following the artist, or from the
  // manager. Rendering it as a pressed toggle claimed a control that does nothing —
  // clicking never un-wanted it, because the reason lives elsewhere.
  const derivedWant = g.wanted && !explicitlyWanted;
  // Stronger than derived, and true whether or not the album is wanted: a manager
  // owns identity for this artist, so every write here is a 409. An album Lidarr
  // does *not* monitor used to show a live "Want" button that only failed on click.
  const locked = !g.identity_editable;

  // A mirrored want whose authority no longer governs the artist: the manager was
  // deleted, or the artist was detached before this row was re-labelled. Nothing
  // reconciles it — the Lidarr sync returns early when no manager is configured, and
  // that is deliberate, since it cannot tell "unmonitored" from "gone" — so without an
  // affordance here the row is permanently stuck: derived, so the toggle is frozen,
  // and pointing at an authority that cannot be asked to change its mind.
  const stale = derivedWant && g.wanted_source === "manager" && !managerGoverns;

  // What was actually asked for, in plain words — a refined want should never be a
  // mystery from the list.
  const wantSummary = (() => {
    if (!g.wanted || derivedWant) return "";
    const editions = g.desired_releases?.length ?? 0;
    const tracks = g.desired_recordings?.length ?? 0;
    const where = editions > 0 ? `${editions} edition${editions === 1 ? "" : "s"}` : "any edition";
    const what = tracks > 0 ? `${tracks} track${tracks === 1 ? "" : "s"}` : "whole album";
    return `${where} · ${what}`;
  })();

  /**
   * Turns a derived want into an explicit one, so it survives unfollowing or a
   * change of manager. Kept as its own labelled action rather than as a second
   * meaning for the Wanted toggle: "pressing an on toggle" that leaves it on and
   * quietly changes *why* is not a state change a user can predict.
   */
  const pinWanted = async () => {
    setBusy(true);
    try {
      await api.post(`/artists/${artistMbid}/desires`, {
        release_group_mb_id: g.mb_id,
        release_mb_id: "",
        title: g.title,
        primary_type: g.primary_type,
        secondary_types: g.secondary_types,
        first_release_date: g.first_release_date,
        ...target,
      });
      onChanged();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  // Both forms of "stop wanting this" remove the same rows: the "any edition" want and
  // every pinned edition of the group. One function, so an edition can never be left
  // behind by whichever button was pressed.
  const clearWants = async () => {
    for (const rel of ["", ...(g.desired_releases ?? [])]) {
      // Only this view's wants: another library's want for the album is its own.
      const q = new URLSearchParams({ release_group_mb_id: g.mb_id, release_mb_id: rel, ...target });
      await api.del(`/artists/${artistMbid}/desires?${q.toString()}`);
    }
  };

  /**
   * Removes a want whose authority is gone. Its own action rather than un-freezing
   * the toggle: the toggle means "I want this / I do not", and this row's want was
   * never the user's answer to that — it is someone else's answer that outlived them.
   */
  const dismissWant = async () => {
    setBusy(true);
    try {
      await clearWants();
      onChanged();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  const toggleWanted = async () => {
    setBusy(true);
    try {
      if (explicitlyWanted) {
        await clearWants();
      } else {
        await api.post(`/artists/${artistMbid}/desires`, {
          release_group_mb_id: g.mb_id,
          release_mb_id: "",
          title: g.title,
          primary_type: g.primary_type,
          secondary_types: g.secondary_types,
          first_release_date: g.first_release_date,
          ...target,
        });
      }
      onChanged();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <tr>
      <td>
        <Artwork entity="release-group" mbid={g.mb_id} name={g.title} px={26} />
      </td>
      <td>
        <DiskMarker owned={g.owned} complete={g.complete} what="tracks" />
      </td>
      <td style={{ color: "var(--text)" }}>
        <div className="row" style={{ gap: 8 }}>
          {/* The album page lists every edition and what is owned of each, so it is
              a browsing destination for anything in the catalogue — not only for
              what is already wanted. */}
          <Link
            to={`/collection/${artistMbid}/${g.mb_id}${artist?.view_library_id ? `?library=${artist.view_library_id}` : ""}`}
            style={{ color: "var(--text)" }}
          >
            {g.title}
          </Link>
          <MBLink entity="release-group" mbid={g.mb_id} />
          {/* The album in the Lidarr that holds it, when one does — the way to act on
              a missing album where it would be fetched from. */}
          <ExternalLinks links={g.links} />
          {showLibraries && <LibraryTags copies={g.libraries ?? []} total={g.total_tracks} />}
          {note && (
            <span className="mono" style={{ fontSize: 11, color: "var(--warning-text)" }} title={note.title}>
              ⚠ {note.label}
            </span>
          )}
          <QualityLabel g={g} />
        </div>
      </td>
      <td className="mono dim" style={{ fontSize: 11 }}>
        {[g.primary_type, g.secondary_types].filter(Boolean).join(" · ") || "—"}
      </td>
      <td className="num dim mono" style={{ fontSize: 11 }}>{(g.first_release_date || "").slice(0, 4) || "—"}</td>
      <td className="num mono" style={{ fontSize: 11, color: partial ? "var(--warning-text)" : "var(--text-dim)" }}>
        {/* The count is the way to the files behind it, in the library this view reads. */}
        {g.owned_tracks > 0 ? (
          <button
            type="button"
            className="railref mono"
            style={{ fontSize: 11, color: "inherit", margin: 0, textDecoration: "underline dotted", textUnderlineOffset: 3 }}
            onClick={() => setShowItems(true)}
            title={artist?.view_library_id ? "The files of this album in this library" : "The files of this album"}
          >
            {g.owned_tracks}/{g.total_tracks}
          </button>
        ) : g.total_tracks > 0 ? (
          `${g.owned_tracks}/${g.total_tracks}`
        ) : (
          "—"
        )}
        {showItems && (
          <ItemsModal
            mbid={g.mb_id}
            title={g.title}
            libraryId={artist?.view_library_id}
            onClose={() => setShowItems(false)}
          />
        )}
        {/* The counts describe the best-owned edition only, so owning a second
            pressing would otherwise be invisible here. */}
        {g.owned_editions > 1 && (
          <span
            className="dim"
            title={`${g.owned_editions} editions on disk — the count is the best-owned one. Open the album to see each.`}
          >
            {" "}×{g.owned_editions}
          </span>
        )}
      </td>
      <td>
        {derivedWant ? (
          // Derived state, so it reads as a fact about the album rather than as
          // something to click. The pill names the authority; the tooltip says
          // where to change it.
          <span
            title={
              stale
                ? "Left behind by a manager that no longer governs this artist. Pin it to keep it, or dismiss it."
                : g.wanted_source === "manager"
                  ? `${manager} monitors this album. Change it in ${manager}, or pin it here to keep it regardless.`
                  : "Wanted because you follow this artist. Change the follow settings above, or pin it to keep it if you stop following."
            }
          >
            <Pill kind="off">{stale ? "was managed" : g.wanted_source === "manager" ? manager : "auto"}</Pill>
          </span>
        ) : wantSummary ? (
          <span className="mono" style={{ fontSize: 11, color: "var(--accent-text)" }} title="Explicitly wanted">
            {wantSummary}
          </span>
        ) : (
          <span className="dim">—</span>
        )}
        <ShortfallBadge outstanding={g.outstanding} />
      </td>
      <td>
        <div className="row" style={{ justifyContent: "flex-end", gap: 6 }}>
          {/* A toggle, not a command: "Want" when off, "Wanted" when on, so the
              label carries the state rather than leaving it to the accent fill.
              A derived want is not this control's to switch off, so it is frozen
              (disabled, still pressed) and Pin is offered instead — a toggle whose
              off direction silently does nothing is worse than a disabled one. */}
          <button
            className={g.wanted ? "btn btn-primary btn-sm" : "btn btn-secondary btn-sm"}
            aria-pressed={g.wanted}
            disabled={busy || derivedWant || locked}
            title={
              locked
                ? editBlockedReason(artist) ?? `${manager} decides what is wanted for this artist. Add it in ${manager}; Autotaggerr mirrors what it monitors.`
                : explicitlyWanted
                  ? "Wanted. Click to remove."
                  : derivedWant
                    ? g.wanted_source === "manager"
                      ? `Wanted because ${manager} monitors it — not something this page can switch off. Pin it to keep it regardless.`
                      : "Wanted because you follow this artist — not something this row can switch off. Unfollow above, or pin it to keep it."
                    : `Not wanted. Click to want this album${where ? ` in ${where}` : ""} — any edition, whole album.`
            }
            onClick={toggleWanted}
          >
            {g.wanted ? "Wanted" : "Want"}
          </button>
          {/* Pinning writes a want, which a manager-owned artist rejects — so it is
              offered only where it can succeed. */}
          {derivedWant && !locked && (
            <button
              className="btn btn-secondary btn-sm"
              disabled={busy}
              title="Ask for this album explicitly, so it stays wanted even if the reason above goes away"
              onClick={pinWanted}
            >
              Pin
            </button>
          )}
          {/* Offered only when nothing can recreate the row. While the manager still
              governs, dismissing would be undone by its next sync — a button that
              works and then silently reverts is worse than no button. */}
          {stale && (
            <button
              className="btn btn-ghost btn-sm"
              disabled={busy}
              title="Remove this want. It came from a manager that no longer decides for this artist, and nothing will bring it back. Files on disk are not touched."
              onClick={dismissWant}
            >
              Dismiss
            </button>
          )}
        </div>
      </td>
    </tr>
  );
}

/**
 * Who decides what is wanted for this artist, and how to change that.
 *
 * It renders in all three states rather than only where there is a button, because
 * "Autotaggerr decides this one" is the answer to the same question and a panel that
 * disappears once answered leaves the user unsure whether they ever answered it. The
 * natively-managed case is a sentence with no control, which is the honest shape:
 * there is no authority to take back.
 */
/**
 * Whether this is one of your artists, and the way to say otherwise. The rule decides
 * by default (added, followed, wanted, listed in Lidarr, the artist of an album you
 * own); this is the override, in the disclosure because it is set once.
 */
function ManagedSetting({
  artist,
  busy,
  onSet,
  onRemove,
}: {
  artist: CollectionArtist;
  busy: boolean;
  onSet: (on: boolean) => void;
  /** Set only when the artist can be removed: nothing of theirs on disk. */
  onRemove?: () => void;
}) {
  return (
    <div className="card">
      <div className="row" style={{ gap: 8, marginBottom: 8 }}>
        <span className="eyebrow">Your artists</span>
      </div>
      <div className="row" style={{ justifyContent: "space-between", gap: 16, alignItems: "flex-start" }}>
        <div className="dim" style={{ fontSize: 11, maxWidth: "58ch" }}>
          {artist.managed
            ? `Managed: ${MANAGED_REASON[artist.managed_reason ?? ""] ?? "yours"}. Listed under Managed in the collection and drawn in the Insights graph. Stopping moves them to Other artists in your files; their files are not touched.`
            : "Not one of your artists: here because a file credits them. Nothing of theirs is wanted and their discography is not read."}
        </div>
        <div className="row" style={{ gap: 8, flex: "none" }}>
          {artist.managed ? (
            <button className="btn btn-secondary btn-sm" disabled={busy} onClick={() => onSet(false)}>
              Stop managing
            </button>
          ) : (
            <button className="btn btn-secondary btn-sm" disabled={busy} onClick={() => onSet(true)}>
              Manage
            </button>
          )}
          {onRemove && (
            <button
              className="btn btn-secondary btn-sm"
              style={{ color: "var(--danger)" }}
              disabled={busy}
              title="Nothing of theirs is on disk, so they can be removed from the collection entirely"
              onClick={onRemove}
            >
              Remove artist
            </button>
          )}
        </div>
      </div>
    </div>
  );
}

function ManagerAuthority({
  artist,
  busy,
  onDetach,
  onReattach,
}: {
  artist: CollectionArtist;
  busy: boolean;
  onDetach: () => void;
  onReattach: () => void;
}) {
  return (
    <div className="card">
      <div className="row" style={{ gap: 8, marginBottom: 8 }}>
        <span className="eyebrow">Authority</span>
      </div>
      <div className="row" style={{ justifyContent: "space-between", gap: 16, alignItems: "flex-start" }}>
        <div className="dim" style={{ fontSize: 11, maxWidth: "58ch" }}>
          {artist.manager_detached
            ? "Detached. Autotaggerr decides what is wanted for this artist, even though its files live in a managed library. The wants it kept from the manager are yours now."
            : artist.detachable
              ? artist.managed_by === "mixed"
                ? "Lidarr decides what is wanted in its own library, and Autotaggerr mirrors it; the other libraries are already yours. Detaching takes Lidarr's library over too, and keeps what Lidarr already decided."
                : "Lidarr decides what is wanted for this artist, and Autotaggerr mirrors it. Detaching takes that over and keeps what Lidarr already decided."
              : "Autotaggerr already decides what is wanted for this artist — no manager governs it, so there is nothing to detach."}
        </div>
        {artist.manager_detached ? (
          <button className="btn btn-secondary btn-sm" disabled={busy} onClick={onReattach}>
            Reattach
          </button>
        ) : artist.detachable ? (
          <button className="btn btn-secondary btn-sm" disabled={busy} onClick={onDetach}>
            Detach
          </button>
        ) : null}
      </div>
    </div>
  );
}

/**
 * Following is a convenience — it auto-wants a *shape* of release — never a
 * precondition for picking albums by hand. The panel states what will be wanted,
 * because "follow" on its own tells you nothing.
 *
 * It is a disclosure below the header rather than a permanent card: the toggle is
 * the part you need every visit, and the type checkboxes are the part you set once.
 */
function FollowSettings({
  artist,
  busy,
  onChange,
  manager,
}: {
  artist: CollectionArtist;
  busy: boolean;
  onChange: (body: Record<string, unknown>) => void;
  manager: string;
}) {
  // When a manager owns the artist it decides what is wanted, so these controls are
  // frozen rather than hidden: the settings are still real and still shown, they
  // just do not govern until the artist is natively managed.
  const frozen = !artist.follow_governs;
  const shape = { follow_types: artist.follow_types ?? "", follow_secondary: artist.follow_secondary, follow_from_year: artist.follow_from_year || 0 };
  const nativeLibraries = (artist.libraries ?? []).filter((l) => l.authority === "autotaggerr");
  const followingIn = new Set(artist.following_in ?? []);

  return (
    <div className="card" style={frozen ? { opacity: 0.75 } : undefined}>
      {/* No "Managed by" pill here: the header carries it, and two pills for one
          fact in one viewport is the duplication the style guide warns about. The
          sentence below says the same thing with the detail this panel needs. */}
      <div className="row" style={{ gap: 8, marginBottom: 8 }}>
        <span className="eyebrow">Automatically want</span>
      </div>
      <div className="dim" style={{ fontSize: 11, marginBottom: 10 }}>
        {frozen
          ? `${editBlockedReason(artist) ?? `${manager} decides what is wanted for this artist; Autotaggerr mirrors it.`} These settings are kept but do not apply.`
          : artist.following
            ? `Following wants ${describeFollow(shape)}, as they are released${followingInNames(artist, nativeLibraries)}.`
            : `Not following${editLibraryName(artist) ? ` in ${editLibraryName(artist)}` : ""}. These are what a follow would want.`}
      </div>
      <FollowFields value={shape} onChange={onChange} disabled={busy || frozen} idPrefix="artist-follow" />
      {/* One set of settings, wanted into any of the artist's native libraries. Only
          where there is a choice: with one native library "into" says nothing. Each
          box is the same switch the Follow button is, aimed at that library, so the
          server decides what unticking the last one, or one of "every", means. Live
          even while the settings above are frozen: ticking a native library is how an
          artist Lidarr governs elsewhere starts being followed here. */}
      {nativeLibraries.length > 1 && (
        <div className="row" style={{ gap: 12, marginTop: 10, flexWrap: "wrap" }}>
          <span className="flabel" style={{ margin: 0 }}>Into</span>
          {nativeLibraries.map((l) => (
            <label key={l.library_id} className="row" style={{ gap: 6, cursor: "pointer", fontSize: 12 }}>
              <input
                type="checkbox"
                checked={followingIn.has(l.library_id)}
                disabled={busy}
                onChange={(e) => onChange({ monitored: e.target.checked, library_id: l.library_id })}
              />
              {l.name}
            </label>
          ))}
        </div>
      )}
    </div>
  );
}

/**
 * The quality this artist's albums are wanted in: each native library's own profile,
 * or one override for the artist. Absent when no library of theirs is native — Lidarr
 * decides quality in its own, so there would be nothing for a choice here to change.
 */
function QualitySettings({ artist, libraries, onSaved }: { artist: CollectionArtist; libraries: Library[]; onSaved: () => void }) {
  const toast = useToast();
  const profiles = useFetch<QualityProfile[]>(() => api.get("/quality-profiles"));
  const [busy, setBusy] = useState(false);
  const native = (artist.libraries ?? []).filter((l) => l.authority === "autotaggerr");
  if (native.length === 0) return null;

  const profileName = (id: string | null | undefined) => (id ? profiles.data?.find((p) => p.id === id)?.name : undefined);
  const override = artist.quality_profile_id;
  // What the libraries would use without an override: "Music: Lossless · Sandbox: none".
  const ownProfiles = native
    .map((l) => `${native.length > 1 ? `${l.name}: ` : ""}${profileName(libraries.find((x) => x.id === l.library_id)?.quality_profile_id) ?? "none"}`)
    .join(" · ");

  const save = async (id: string) => {
    setBusy(true);
    try {
      await api.put(`/artists/${artist.mb_id}/quality-profile`, { quality_profile_id: id || null });
      onSaved();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="card">
      <div className="row" style={{ gap: 8, marginBottom: 8 }}>
        <span className="eyebrow">Quality</span>
      </div>
      <div className="dim" style={{ fontSize: 11, marginBottom: 10 }}>
        {override
          ? `Wanted in ${profileName(override) ?? "a deleted profile"}, whatever the library says.`
          : `Wanted in each library's own profile (${ownProfiles}).`}{" "}
        A wanted album held below the cutoff is marked Upgrade.
      </div>
      <select className="select" style={{ maxWidth: 320 }} value={override ?? ""} disabled={busy || !profiles.data}
        onChange={(e) => save(e.target.value)} aria-label="Quality profile for this artist">
        <option value="">Each library's own</option>
        {(profiles.data ?? []).map((p) => (
          <option key={p.id} value={p.id}>{p.name}</option>
        ))}
      </select>
    </div>
  );
}

/** ", into A and B" when following names libraries among several; "" otherwise. */
function followingInNames(artist: CollectionArtist, nativeLibraries: { library_id: string; name: string }[]): string {
  if (nativeLibraries.length < 2) return "";
  const names = nativeLibraries.filter((l) => (artist.following_in ?? []).includes(l.library_id)).map((l) => l.name);
  if (names.length === 0 || names.length === nativeLibraries.length) return names.length ? ", into every library" : "";
  return `, into ${names.length === 1 ? names[0] : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`}`;
}

/**
 * The albums under this artist whose IDs resolve nowhere, and the one thing that can
 * fix them — asking the manager to re-read the artist. The Migrations page has the same
 * action per row; this is where someone looking at the artist meets the problem.
 *
 * Its states mirror that page's: offered, already in flight, or held by a manager
 * setting — which is stated rather than hidden behind a button that does nothing.
 */
function RepairNote({
  repair,
  mbid,
  onQueued,
}: {
  repair: NonNullable<ArtistDetail["repair"]>;
  mbid: string;
  onQueued: () => void;
}) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const n = repair.albums.length;
  const held = (repair.held_by?.length ?? 0) > 0;

  const ask = async () => {
    setBusy(true);
    try {
      await api.post(`/artists/${mbid}/repair-albums`);
      toast("info", "Asking the manager to re-read this artist — see Activity");
      onQueued();
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="note note-warn">
      <strong>
        {n} {n === 1 ? "album has an ID" : "albums have IDs"} MusicBrainz no longer resolves
      </strong>
      <span>
        The manager still lists {n === 1 ? "it" : "them"} under {n === 1 ? "that ID" : "those IDs"}, usually because its
        metadata service re-keyed the {n === 1 ? "album" : "albums"} since. A refresh of this artist in the manager
        corrects the IDs, or drops what no longer exists.{" "}
        {held && (
          <>Artist refresh is turned off for {repair.held_by!.join(", ")}, so it cannot be asked from here — turn it on under Managers, or refresh the artist in Lidarr yourself. </>
        )}
        <Link to="/migrations">See them on MusicBrainz changes</Link>
      </span>
      {!held && (
        <div className="row" style={{ marginTop: 6 }}>
          <button className="btn btn-secondary btn-sm" disabled={busy || repair.queued} onClick={ask}>
            {repair.queued ? "Manager is re-reading…" : "Ask the manager"}
          </button>
        </div>
      )}
    </div>
  );
}

/**
 * The manager no longer lists this artist. Usually that is the manager having moved
 * them to a new MBID — which the sync pairs by itself when the name stayed the same,
 * so what reaches this notice is mostly a re-key that renamed them too. Joining them
 * to the artist the manager lists now carries the albums, editions and wants across.
 */
function MissingFromManagerNote({ artist, manager }: { artist: CollectionArtist; manager: string }) {
  const [asking, setAsking] = useState(false);
  return (
    <div className="note note-warn">
      <strong>{manager} no longer lists this artist</strong>
      <span>
        Noticed by the sync on {new Date(artist.manager_missing_at!).toLocaleDateString()}. If {manager} moved them to
        a new ID — often with a new name — join them to the artist it lists now, and their albums and wants follow.
        Otherwise, re-add them in {manager}, or detach them from it under Settings.
      </span>
      <div className="row" style={{ marginTop: 6 }}>
        <button className="btn btn-secondary btn-sm" onClick={() => setAsking(true)}>Same artist as…</button>
      </div>
      {asking && <SameArtistDialog artist={artist} manager={manager} onCancel={() => setAsking(false)} />}
    </div>
  );
}

function SameArtistDialog({
  artist,
  manager,
  onCancel,
}: {
  artist: CollectionArtist;
  manager: string;
  onCancel: () => void;
}) {
  const toast = useToast();
  const navigate = useNavigate();
  const candidates = useFetch<{ mb_id: string; name: string; manager: string }[]>(
    () => api.get(`/artists/${artist.mb_id}/manager-candidates`),
    [artist.mb_id],
  );
  const [filter, setFilter] = useState("");
  const [target, setTarget] = useState("");
  const [busy, setBusy] = useState(false);
  const shown = (candidates.data ?? []).filter((c) => c.name.toLowerCase().includes(filter.trim().toLowerCase()));

  const confirm = async () => {
    setBusy(true);
    try {
      const res = await api.post<{ artist_mb_id: string }>(`/artists/${artist.mb_id}/same-as`, { artist_mb_id: target });
      toast("info", "Joined — the albums now sit under the artist's new ID");
      navigate(`/collection/${res.artist_mb_id}`, { replace: true });
    } catch (e) {
      toast("err", errMsg(e));
      setBusy(false);
    }
  };

  return (
    <ConfirmDialog
      title="Same artist as…"
      busy={busy}
      confirmLabel="Join artists"
      confirmDisabled={!target}
      body={
        <>
          <span>
            Pick the artist {manager} lists now that <strong>{artist.name}</strong> became. Their albums, editions and
            wants move to that ID and follow settings are merged. No files are touched.
          </span>
          {candidates.err ? (
            <ErrorNote message={candidates.err} />
          ) : candidates.loading ? (
            <span className="muted">Asking {manager} for its artists…</span>
          ) : (candidates.data ?? []).length === 0 ? (
            <span className="muted">{manager} lists no artist the collection does not already hold.</span>
          ) : (
            <>
              <input
                className="input"
                placeholder="Filter by name…"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
              />
              <select className="select" size={8} value={target} onChange={(e) => setTarget(e.target.value)}>
                {shown.map((c) => (
                  <option key={c.mb_id} value={c.mb_id}>
                    {c.name}
                  </option>
                ))}
              </select>
            </>
          )}
        </>
      }
      onConfirm={confirm}
      onCancel={onCancel}
    />
  );
}
