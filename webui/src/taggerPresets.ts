import { MediaServer, MediaServerType, TaggerProfile } from "./types";

/**
 * The tagger settings each kind of media server cares about. One table for the presets
 * (what to fill in) and the warnings (what makes the server show something wrong), so
 * the two cannot disagree. Measured in docs/tagging.md.
 *
 * This only ever fills in a form or writes a sentence. What reaches a file is decided by
 * the saved profile, never by which server is linked.
 */
type PresetKey =
  | "mp3_multi_value_tags"
  | "single_record_label"
  | "musicbrainz_release_type"
  | "original_date_as_date"
  | "full_album_artist"
  | "artist_sort_lists"
  | "release_comment"
  | "ignore_redundant_contributing_artists";

interface ServerSetting {
  key: PresetKey;
  value: boolean;
  /** What the server shows with the opposite value. Only where that is wrong, not where
   *  the preset is a nicety: a warning nobody needs to act on hides the ones they do. */
  wrong?: string;
}

export const SERVER_LABEL: Record<MediaServerType, string> = { plex: "Plex", navidrome: "Navidrome" };

export const SERVER_SETTINGS: Record<MediaServerType, ServerSetting[]> = {
  plex: [
    { key: "mp3_multi_value_tags", value: false, wrong: "shows only the first genre of an MP3" },
    { key: "full_album_artist", value: false, wrong: "files an album by two artists under one artist with both names" },
    { key: "musicbrainz_release_type", value: false, wrong: "does not recognise a live EP or single" },
    { key: "ignore_redundant_contributing_artists", value: false, wrong: "fills in its own name for a track artist left out" },
    { key: "single_record_label", value: true },
    { key: "original_date_as_date", value: true },
  ],
  navidrome: [
    { key: "mp3_multi_value_tags", value: true, wrong: "shows an MP3 by two artists as one artist named “A; B”" },
    { key: "artist_sort_lists", value: true, wrong: "gives the first artist of a shared credit everybody's sort name" },
    { key: "musicbrainz_release_type", value: true, wrong: "shows a live album as a type of its own, “album; live”" },
    { key: "full_album_artist", value: true },
    { key: "release_comment", value: true },
    { key: "single_record_label", value: false },
    { key: "original_date_as_date", value: true },
  ],
};

/** The settings as the profile form words them. `inverted` ones are shown the other way
 *  up from how they are stored. */
const SETTING_LABEL: Record<PresetKey, { label: string; inverted?: boolean }> = {
  mp3_multi_value_tags: { label: "Write true multi-value tags in MP3s" },
  single_record_label: { label: "Write only one record label" },
  musicbrainz_release_type: { label: "Write release types the way Plex reads them", inverted: true },
  original_date_as_date: { label: "Use the original release date as the date" },
  full_album_artist: { label: "Write every album artist in the album artist tag" },
  artist_sort_lists: { label: "Write a sort name for each artist" },
  release_comment: { label: "Write the edition's comment" },
  ignore_redundant_contributing_artists: { label: "Leave out a track artist that repeats the album artist" },
};

export interface SettingAdvice {
  label: string;
  /** What the checkbox in the form should be. */
  on: boolean;
  wrong?: string;
}

function advice(s: ServerSetting): SettingAdvice {
  const { label, inverted } = SETTING_LABEL[s.key];
  return { label, on: inverted ? !s.value : s.value, wrong: s.wrong };
}

/** What a preset would change in this profile, and the patch that changes it. */
export function presetFor(type: MediaServerType, profile: TaggerProfile): { patch: Partial<TaggerProfile>; changes: SettingAdvice[] } {
  const differing = SERVER_SETTINGS[type].filter((s) => !!profile[s.key] !== s.value);
  return {
    patch: Object.fromEntries(differing.map((s) => [s.key, s.value])),
    changes: differing.map(advice),
  };
}

/** Each kind of server that would show something wrong under this profile, and why.
 *  Disabled servers are left out, and so is a profile that writes no tags. */
export function profileMismatches(profile: TaggerProfile, servers: MediaServer[]): { type: MediaServerType; problems: SettingAdvice[] }[] {
  if (!profile.write_tags) return [];
  const types = new Set(servers.filter((s) => s.enabled).map((s) => s.type));
  return (Object.keys(SERVER_SETTINGS) as MediaServerType[])
    .filter((type) => types.has(type))
    .map((type) => ({ type, problems: presetFor(type, profile).changes.filter((c) => c.wrong) }))
    .filter((m) => m.problems.length > 0);
}
