import { Fragment, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api";
import { useFetch } from "../hooks";
import type { ReleaseTracks, WantedRow } from "../types";
import { ErrorNote, Skeleton } from "./ui";
import { Artwork } from "./Artwork";
import { CoverageBar } from "./CoverageBar";
import { ShortfallBadge } from "./ShortfallBadge";
import { Browse, FilterChip, Pager, SortHeader, TableToolbar, matches, usePaging, useSorted } from "./browse";

type Kind = "missing" | "incomplete" | "songs";

/** An edition in words: "Tarzan (NO, 1999, CD)", or its own title alone when that is all there is. */
export function editionText(row: WantedRow): string {
  const e = row.edition;
  if (!e) return "an edition not named here";
  const facts = [e.country, (e.date || "").slice(0, 4), e.format].filter(Boolean).join(", ");
  const name = e.disambiguation ? `${e.title} — ${e.disambiguation}` : e.title;
  return facts ? `${name} (${facts})` : name;
}

/** What was asked for, in plain words. */
function wantedText(row: WantedRow): string {
  switch (row.kind) {
    case "album":
      return "Any edition";
    case "edition":
      return editionText(row);
    case "songs":
      return `${row.wanted_songs} song${row.wanted_songs === 1 ? "" : "s"}${row.release_mb_id ? ` from ${editionText(row)}` : ", any edition"}`;
  }
}

const SOURCE_LABEL: Record<WantedRow["source"], string> = {
  explicit: "Picked",
  auto: "Followed",
  manager: "Lidarr",
};

const SORT: Record<string, (r: WantedRow) => string | number> = {
  artist: (r) => `${r.artist_name}\u0000${r.title}`,
  album: (r) => r.title,
  released: (r) => r.first_release_date || "9999",
  since: (r) => r.wanted_since ?? "",
};

/**
 * The Collection page's Wanted tab: every want not fully on disk, across all artists,
 * one row per want — so a wanted edition of an album you already own, and a few songs
 * from an edition, are listed as what they are rather than folded into the album.
 */
export function WantedList({ browse, library, libraries }: { browse: Browse; library: string; libraries: { id: string; name: string }[] }) {
  const { data, err, loading } = useFetch<WantedRow[]>(
    () => api.get(library ? `/wanted?library=${encodeURIComponent(library)}` : "/wanted"),
    [library]
  );
  const [open, setOpen] = useState<string | null>(null);
  const rows = data ?? [];
  const first = loading && !data;

  const kindOf = (r: WantedRow): Kind => (r.kind === "songs" ? "songs" : r.state === "missing" ? "missing" : "incomplete");
  const kind = browse.flag("want") as Kind | null;
  const source = browse.flag("source");
  const counts: Record<Kind, number> = { missing: 0, incomplete: 0, songs: 0 };
  const sources = new Map<string, number>();
  for (const r of rows) {
    counts[kindOf(r)]++;
    sources.set(r.source, (sources.get(r.source) ?? 0) + 1);
  }

  const filtered = rows.filter(
    (r) =>
      matches(browse.query, r.artist_name, r.title, r.edition?.title, r.edition?.country) &&
      (!kind || kindOf(r) === kind) &&
      (!source || r.source === source)
  );
  const sortKey = SORT[browse.sort] ? browse.sort : "artist";
  const shown = useSorted(filtered, SORT[sortKey], browse.dir);
  const paging = usePaging(browse, shown.length);
  const page = shown.slice(paging.offset, paging.offset + paging.pageSize);
  const toggleKind = (k: Kind) => browse.setFlag("want", kind === k ? null : k);
  const keyOf = (r: WantedRow) => `${r.release_group_mb_id}:${r.kind}:${r.release_mb_id}`;

  return (
    <>
      <TableToolbar
        browse={browse}
        placeholder="Filter wanted"
        showing={
          first ? undefined : paging.pageCount > 1 ? `${paging.from}–${paging.to} of ${shown.length}` : `${shown.length} of ${rows.length}`
        }
      >
        {!first && (
          <>
            <FilterChip on={kind === "missing"} count={counts.missing} label="Missing"
              title="Wanted albums and editions with nothing on disk"
              onClick={() => toggleKind("missing")} />
            <FilterChip on={kind === "incomplete"} count={counts.incomplete} label="Incomplete" tone="warn"
              title="Wanted albums and editions on disk, but short of tracks"
              onClick={() => toggleKind("incomplete")} />
            <FilterChip on={kind === "songs"} count={counts.songs} label="Songs"
              title="Particular songs you asked for that are not all on disk"
              onClick={() => toggleKind("songs")} />
            {(sources.size > 1 || source) && (
              <select
                className="input"
                style={{ width: "auto" }}
                value={source ?? ""}
                aria-label="Wanted by"
                onChange={(e) => browse.setFlag("source", e.target.value || null)}
              >
                <option value="">Any reason</option>
                {(["explicit", "auto", "manager"] as const)
                  .filter((s) => sources.has(s) || s === source)
                  .map((s) => (
                    <option key={s} value={s}>{`${SOURCE_LABEL[s]} (${sources.get(s) ?? 0})`}</option>
                  ))}
              </select>
            )}
            {libraries.length > 1 && (
              <select
                className="input"
                style={{ width: "auto" }}
                value={library}
                aria-label="Library"
                title="Read the wants of one library, against what that library holds"
                onChange={(e) => browse.setFlag("library", e.target.value || null)}
              >
                <option value="">All libraries</option>
                {libraries.map((l) => (
                  <option key={l.id} value={l.id}>{l.name}</option>
                ))}
              </select>
            )}
          </>
        )}
      </TableToolbar>

      {err && <ErrorNote message={err} />}
      {!err && !first && shown.length === 0 ? (
        <div className="card">
          <div className="dim" style={{ fontSize: 12 }}>
            {rows.length > 0
              ? "No wanted item matches this filter."
              : "Everything you want is on disk. Want an album, an edition or a few songs from an artist's page, and anything not on disk is listed here."}
          </div>
        </div>
      ) : (
        !err && (
          <div className="tablewrap" aria-busy={first || undefined}>
            {first && <span className="sr-only" role="status">Loading what is wanted…</span>}
            <table className="data">
              <thead>
                <tr>
                  <th style={{ width: 30 }}></th>
                  <SortHeader browse={browse} sortKey="album">Album</SortHeader>
                  <th>Wanted</th>
                  <th style={{ width: 130 }}>On disk</th>
                  <th>What is missing</th>
                  <SortHeader browse={browse} sortKey="released" align="right">Released</SortHeader>
                  <SortHeader browse={browse} sortKey="since" align="right" defaultDir="desc">Wanted since</SortHeader>
                  <th style={{ width: 32 }}></th>
                </tr>
              </thead>
              <tbody>
                {first &&
                  Array.from({ length: 6 }, (_, i) => (
                    <tr key={i}>
                      <td colSpan={8}><Skeleton w="60%" /></td>
                    </tr>
                  ))}
                {page.map((r) => {
                  const key = keyOf(r);
                  const expandable = r.kind === "songs" && !!r.release_mb_id;
                  const isOpen = open === key;
                  return (
                    <Fragment key={key}>
                      <tr>
                        <td>
                          <Artwork entity="release-group" mbid={r.release_group_mb_id} name={r.title} px={26} />
                        </td>
                        <td style={{ color: "var(--text)" }}>
                          <Link
                            to={`/collection/${r.artist_mb_id}/${r.release_group_mb_id}${library ? `?library=${library}` : ""}`}
                            style={{ color: "var(--text)" }}
                          >
                            {r.title}
                          </Link>
                          <div style={{ fontSize: 11 }}>
                            <Link to={`/collection/${r.artist_mb_id}`} className="muted">{r.artist_name}</Link>
                          </div>
                        </td>
                        <td style={{ fontSize: 12 }}>
                          {wantedText(r)}
                          <div className="dim" style={{ fontSize: 11 }}>{SOURCE_LABEL[r.source]}</div>
                        </td>
                        <td>
                          <div className="row" style={{ gap: 6 }}>
                            <CoverageBar
                              total={r.total_tracks}
                              owned={r.owned_tracks}
                              label={r.kind === "songs" ? "Songs" : "Tracks"}
                              width={70}
                              proportional
                            />
                            {r.total_tracks > 0 && (
                              <span className="mono dim" style={{ fontSize: 11 }}>{r.owned_tracks}/{r.total_tracks}</span>
                            )}
                          </div>
                        </td>
                        <td>
                          <ShortfallBadge outstanding={[r]} editionName={() => (r.edition ? editionText(r) : undefined)} />
                        </td>
                        <td className="num dim mono" style={{ fontSize: 11 }}>{(r.first_release_date || "").slice(0, 4) || "—"}</td>
                        <td className="num dim mono" style={{ fontSize: 11 }}>{r.wanted_since ? r.wanted_since.slice(0, 10) : "—"}</td>
                        <td>
                          {expandable && (
                            <button
                              type="button"
                              className="twisty"
                              aria-expanded={isOpen}
                              aria-label={isOpen ? "Hide the missing songs" : "Show the missing songs"}
                              onClick={() => setOpen(isOpen ? null : key)}
                            >
                              {isOpen ? "▼" : "▶"}
                            </button>
                          )}
                        </td>
                      </tr>
                      {isOpen && (
                        <tr className="detail-row">
                          <td colSpan={8}>
                            <MissingSongs releaseMbid={r.release_mb_id} missing={r.missing_recordings} />
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  );
                })}
              </tbody>
            </table>
          </div>
        )
      )}
      <Pager paging={paging} unit="wanted items" />
    </>
  );
}

/** The titles of the songs still missing, read from the edition's tracklist when opened. */
function MissingSongs({ releaseMbid, missing }: { releaseMbid: string; missing: string[] }) {
  const tracks = useFetch<ReleaseTracks>(() => api.get(`/releases/${releaseMbid}/tracks`), [releaseMbid]);
  if (tracks.err) return <div className="detail-body dim">The tracklist could not be loaded: {tracks.err}</div>;
  if (!tracks.data) return <div className="detail-body dim">Loading the tracklist…</div>;
  const want = new Set(missing);
  const list = tracks.data.tracks.filter((t) => want.has(t.recording_id));
  return (
    <div className="detail-body">
      <p className="dim" style={{ fontSize: 11 }}>Not on disk:</p>
      <ul style={{ margin: 0, paddingLeft: 18 }}>
        {list.map((t) => (
          <li key={t.track_id}>
            <span className="mono dim" style={{ fontSize: 11 }}>{t.number}</span> {t.title}
          </li>
        ))}
        {list.length < want.size && (
          <li className="dim">
            {want.size - list.length} song{want.size - list.length === 1 ? "" : "s"} not on this edition's tracklist
          </li>
        )}
      </ul>
    </div>
  );
}
