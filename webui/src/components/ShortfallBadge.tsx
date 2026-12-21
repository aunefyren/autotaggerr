import type { Shortfall } from "../types";
import { Pill } from "./ui";

/** The fact a shortfall states, in words: what is not on disk. */
export function shortfallLabel(s: Shortfall, editionName?: string): string {
  if (s.kind === "songs") {
    const missing = s.missing_recordings.length;
    return `${missing} of ${s.wanted_songs} song${s.wanted_songs === 1 ? "" : "s"} missing`;
  }
  const tracks = s.total_tracks > 0 ? `${s.owned_tracks} of ${s.total_tracks} tracks` : "tracks missing";
  if (s.kind === "edition") {
    if (s.state === "missing") return editionName ? `Missing: ${editionName}` : "Edition not on disk";
    return editionName ? `${tracks} of ${editionName}` : `Edition: ${tracks}`;
  }
  return s.state === "missing" ? "Not on disk" : tracks;
}

/**
 * What an album's wants still lack, as a pill whose label is the fact, so it reads
 * without hover. Missing (nothing of the want on disk) is accent, like the Missing
 * column; partial is warning, like the disk marker's ◐. More than one want shows the
 * worst and a count; the title lists them all.
 */
export function ShortfallBadge({
  outstanding,
  editionName,
}: {
  outstanding?: Shortfall[];
  editionName?: (releaseMbid: string) => string | undefined;
}) {
  if (!outstanding || outstanding.length === 0) return null;
  const name = (s: Shortfall) => (s.release_mb_id ? editionName?.(s.release_mb_id) : undefined);
  const [worst, ...rest] = outstanding;
  const title = outstanding.map((s) => shortfallLabel(s, name(s))).join("\n");
  return (
    <span title={title} className="row" style={{ gap: 4 }}>
      <Pill kind={worst.state === "missing" ? "chg" : "warn"}>{shortfallLabel(worst, name(worst))}</Pill>
      {rest.length > 0 && <span className="dim mono" style={{ fontSize: 11 }}>+{rest.length} more</span>}
    </span>
  );
}
