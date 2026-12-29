import { FormEvent, useEffect, useState } from "react";
import { api, errMsg } from "../api";
import { useDebounced, useFetch } from "../hooks";
import { Library, MediaServer, MediaServerType, NamingField, NamingInfo, NamingPreview, NamingTemplates, TaggerProfile } from "../types";
import { EmptyState, ErrorNote, Modal, Pill } from "../components/ui";
import { ProfileMismatch } from "../components/ProfileMismatch";
import { SERVER_LABEL, SettingAdvice, presetFor } from "../taggerPresets";
import { useToast } from "../toast";

export default function TaggerProfiles() {
  const { data, err, loading, reload } = useFetch<TaggerProfile[]>(() => api.get("/tagger-profiles"));
  const [editing, setEditing] = useState<TaggerProfile | null>(null);
  const toast = useToast();

  return (
    <div className="stack">
      <div className="page-head">
        <h1>Tagger profiles</h1>
      </div>
      <p className="muted" style={{ margin: 0, maxWidth: "68ch" }}>
        How tags are written — artist delimiter, whether to remove stale values, and more — and how
        files are named under the library root. A library uses one profile. Whether a measured tempo becomes a BPM tag is set on the library, beside
        tempo analysis.
      </p>

      {err && <ErrorNote message={err} />}
      {!err && !loading && data && data.length === 0 && <EmptyState icon="✎" message="No tagger profiles yet." />}

      {data && data.length > 0 && (
        <div className="tablewrap">
          <table className="data">
            <thead>
              <tr><th>Name</th><th>Writes tags</th><th>Removes stale values</th><th>Artist delimiter</th><th>Naming</th><th style={{ textAlign: "right" }}>Actions</th></tr>
            </thead>
            <tbody>
              {data.map((p) => (
                <tr key={p.id}>
                  <td style={{ color: "var(--text)" }}>{p.name}</td>
                  <td>{p.write_tags ? <Pill kind="ok">Yes</Pill> : <Pill kind="off">No</Pill>}</td>
                  <td>{p.remove_values ? <Pill kind="warn">Yes</Pill> : <Pill kind="off">No</Pill>}</td>
                  <td className="mono" style={{ fontSize: 12 }}>
                    {p.use_custom_artist_delimiter ? `"${p.custom_artist_delimiter}"` : "MusicBrainz default"}
                  </td>
                  <td>{hasCustomNaming(p) ? <Pill kind="chg">Custom</Pill> : <Pill kind="off">Default</Pill>}</td>
                  <td>
                    <div className="row" style={{ justifyContent: "flex-end" }}>
                      <button className="btn btn-secondary btn-sm" onClick={() => setEditing(p)}>Edit</button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {editing && (
        <EditProfile
          profile={editing}
          onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); reload(); toast("ok", "Profile saved"); }}
        />
      )}
    </div>
  );
}

function Check({ label, checked, onChange }: { label: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <label className="row" style={{ gap: 8, cursor: "pointer" }}>
      <input type="checkbox" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span>{label}</span>
    </label>
  );
}

/**
 * Fills in the settings a media server cares about and says which ones changed. It is a
 * way of ticking boxes, not a mode: nothing remembers which preset was used, and every
 * setting can be changed afterwards.
 */
function Presets({ profile, onApply }: { profile: TaggerProfile; onApply: (patch: Partial<TaggerProfile>) => void }) {
  const [applied, setApplied] = useState<{ type: MediaServerType; changes: SettingAdvice[] } | null>(null);
  const apply = (type: MediaServerType) => {
    const { patch, changes } = presetFor(type, profile);
    onApply(patch);
    setApplied({ type, changes });
  };
  return (
    <div className="field">
      <span className="flabel">Fill in for a media server</span>
      <div className="row" style={{ gap: 8 }}>
        {(Object.keys(SERVER_LABEL) as MediaServerType[]).map((type) => (
          <button key={type} type="button" className="btn btn-secondary btn-sm" onClick={() => apply(type)}>{SERVER_LABEL[type]}</button>
        ))}
      </div>
      <div className="muted" style={{ fontSize: 12 }} aria-live="polite">
        {!applied ? (
          "Sets the options below that the server cares about and leaves the rest. You can change any of them afterwards."
        ) : applied.changes.length === 0 ? (
          `Already set for ${SERVER_LABEL[applied.type]}; nothing changed.`
        ) : (
          <>
            Changed for {SERVER_LABEL[applied.type]}, not saved yet:
            <ul style={{ margin: "4px 0", paddingLeft: 18 }}>
              {applied.changes.map((c) => <li key={c.label}>{c.label}: <strong>{c.on ? "on" : "off"}</strong></li>)}
            </ul>
            Once saved, the next Process rewrites every file whose tags differ.
          </>
        )}
      </div>
    </div>
  );
}

function hasCustomNaming(p: TaggerProfile) {
  return !!(
    p.naming_artist_folder ||
    p.naming_album_folder ||
    p.naming_media_folder ||
    p.naming_track_file ||
    p.naming_artist_folder_conflict ||
    p.naming_album_folder_conflict
  );
}

function EditProfile({ profile, onClose, onSaved }: { profile: TaggerProfile; onClose: () => void; onSaved: () => void }) {
  const toast = useToast();
  const [p, setP] = useState<TaggerProfile>(profile);
  const [busy, setBusy] = useState(false);
  const set = (patch: Partial<TaggerProfile>) => setP((cur) => ({ ...cur, ...patch }));
  // The servers of the libraries using this profile, for the warning. Both are extras:
  // if either cannot be read, the form works without it.
  const libraries = useFetch<Library[]>(() => api.get("/libraries"));
  const servers = useFetch<MediaServer[]>(() => api.get("/media-servers"));
  const linkedIds = new Set(
    (libraries.data ?? []).filter((l) => l.tagger_profile_id === profile.id).flatMap((l) => (l.media_servers ?? []).map((m) => m.media_server_id)),
  );
  const linked = (servers.data ?? []).filter((s) => linkedIds.has(s.id));
  const naming = useFetch<NamingInfo>(() => api.get("/naming"));
  // The templates as edited. Null until the defaults arrive, because an empty stored
  // template *means* its default, and the editor has to open on what it means.
  const [templates, setTemplates] = useState<NamingTemplates | null>(null);
  useEffect(() => {
    if (!naming.data) return;
    const d = naming.data.defaults;
    setTemplates({
      artist_folder: profile.naming_artist_folder || d.artist_folder,
      album_folder: profile.naming_album_folder || d.album_folder,
      media_folder: profile.naming_media_folder || d.media_folder,
      track_file: profile.naming_track_file || d.track_file,
      // No default: empty is "none", and is what the editor shows.
      artist_folder_conflict: profile.naming_artist_folder_conflict ?? "",
      album_folder_conflict: profile.naming_album_folder_conflict ?? "",
    });
  }, [naming.data, profile]);
  const settled = useDebounced(templates);
  const preview = useFetch<NamingPreview | null>(
    () => (settled ? api.post<NamingPreview>("/naming/preview", settled) : Promise.resolve(null)),
    [JSON.stringify(settled)],
  );
  const namingErrors = preview.data?.check.errors ?? {};
  const namingBlocked = Object.keys(namingErrors).length > 0;

  // A template equal to its default is stored empty, so the row keeps meaning "the
  // default" rather than freezing today's default into it.
  const stored = (field: NamingField) => {
    if (!templates || !naming.data) return undefined;
    const v = templates[field].trim();
    return v === (naming.data.defaults[field] ?? "") ? "" : v;
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      await api.put(`/tagger-profiles/${profile.id}`, {
        name: p.name,
        write_tags: p.write_tags,
        remove_values: p.remove_values,
        use_current_artist_name: p.use_current_artist_name,
        use_custom_artist_delimiter: p.use_custom_artist_delimiter,
        custom_artist_delimiter: p.custom_artist_delimiter,
        ignore_redundant_contributing_artists: p.ignore_redundant_contributing_artists,
        max_genres: p.max_genres,
        mp3_multi_value_tags: p.mp3_multi_value_tags,
        single_record_label: p.single_record_label,
        musicbrainz_release_type: p.musicbrainz_release_type,
        ignore_remix_editions: p.ignore_remix_editions,
        original_date_as_date: p.original_date_as_date,
        full_album_artist: p.full_album_artist,
        artist_sort_lists: p.artist_sort_lists,
        release_comment: p.release_comment,
        naming_artist_folder: stored("artist_folder"),
        naming_album_folder: stored("album_folder"),
        naming_media_folder: stored("media_folder"),
        naming_track_file: stored("track_file"),
        naming_artist_folder_conflict: stored("artist_folder_conflict"),
        naming_album_folder_conflict: stored("album_folder_conflict"),
      });
      onSaved();
    } catch (e) {
      toast("err", errMsg(e));
      setBusy(false);
    }
  };

  return (
    <Modal title={`Edit ${profile.name}`} onClose={onClose} wide>
      <form onSubmit={submit} className="stack">
        <div className="field">
          <label className="flabel">Name</label>
          <input className="input" value={p.name} onChange={(e) => set({ name: e.target.value })} />
        </div>
        <Presets profile={p} onApply={set} />
        <ProfileMismatch profile={p} servers={linked}>A library using this profile is linked to it.</ProfileMismatch>
        <Check label="Write tags to files" checked={p.write_tags} onChange={(v) => set({ write_tags: v })} />
        <Check label="Remove values that MusicBrainz doesn't provide" checked={p.remove_values} onChange={(v) => set({ remove_values: v })} />
        <Check label="Use the artist's current name" checked={p.use_current_artist_name} onChange={(v) => set({ use_current_artist_name: v })} />
        <Check label="Use a custom artist delimiter" checked={p.use_custom_artist_delimiter} onChange={(v) => set({ use_custom_artist_delimiter: v })} />
        {p.use_custom_artist_delimiter && (
          <div className="field">
            <label className="flabel">Artist delimiter</label>
            <input className="input mono" value={p.custom_artist_delimiter} onChange={(e) => set({ custom_artist_delimiter: e.target.value })} placeholder=" & " />
          </div>
        )}
        <div className="field">
          <Check
            label="Leave out a track artist that repeats the album artist"
            checked={p.ignore_redundant_contributing_artists}
            onChange={(v) => set({ ignore_redundant_contributing_artists: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            On, a track credited only to the album artist gets no <span className="mono">ARTIST</span> or{" "}
            <span className="mono">ARTISTSORT</span> tag. <span className="mono">ARTISTS</span> is always written, and
            a track with a guest (<span className="mono">Snoop Dogg &amp; Daz Dillinger</span>) always keeps its{" "}
            <span className="mono">ARTIST</span>. Leave it off for Plex and Jellyfin, which read the track artist from{" "}
            <span className="mono">ARTIST</span> only: without it, Plex shows a name from its own data, often an old
            one (<span className="mono">Snoop Doggy Dogg</span>), and Jellyfin shows none. Plex already hides a track
            artist that matches the album artist.
          </p>
        </div>
        <div className="field">
          <Check
            label="Write every album artist in the album artist tag"
            checked={p.full_album_artist}
            onChange={(v) => set({ full_album_artist: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            On, an album credited to two artists gets both in <span className="mono">ALBUMARTIST</span>, joined like
            the track artist, as Picard writes it. Leave it off for Plex, which files the joined name as one artist of
            its own; off, only the first artist is written. <span className="mono">ALBUMARTISTS</span> always lists
            them all separately.
          </p>
        </div>
        <div className="field">
          <Check
            label="Write a sort name for each artist"
            checked={p.artist_sort_lists}
            onChange={(v) => set({ artist_sort_lists: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            Adds <span className="mono">ARTISTSSORT</span> and <span className="mono">ALBUMARTISTSSORT</span>. Navidrome
            needs them to sort each artist of a shared credit: without them the first one gets everybody's sort name.
            For MP3s, turn on true multi-value tags as well.
          </p>
        </div>
        <div className="field">
          <label className="flabel">Maximum genres</label>
          <input
            className="input"
            type="number"
            min={1}
            max={50}
            value={p.max_genres || ""}
            onChange={(e) => set({ max_genres: Number(e.target.value) })}
            placeholder="5"
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            MusicBrainz returns every genre that cleared its vote threshold, ranked here by vote count. Blank uses the default of 5.
          </p>
        </div>
        <div className="field">
          <Check
            label="Write true multi-value tags in MP3s"
            checked={p.mp3_multi_value_tags}
            onChange={(v) => set({ mp3_multi_value_tags: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            Uses ID3v2.4's own multi-value form, which Picard, MusicBee, foobar2000 and Navidrome read
            natively. Plex reads tags through ffmpeg, which only sees the first value — so leave this
            off if Plex is your player. FLAC always uses the multi-value form; it costs nothing there.
          </p>
        </div>
        <div className="field">
          <Check
            label="Write only one record label"
            checked={p.single_record_label}
            onChange={(v) => set({ single_record_label: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            Plex shows one record label and runs several together as one it cannot group by
            (<span className="mono">APESHIT;EMPIRE;Mass Appeal</span>). On, files get only the first label
            MusicBrainz lists — the order its editors entered them in, which usually leads with the label the
            release is known by. Applies to FLAC and MP3; catalogue numbers are kept in full.
          </p>
        </div>
        {/* Both stored the other way up, so a profile from before they existed keeps the
            behaviour it always had: checked here is false in the row. */}
        <div className="field">
          <Check
            label="Write release types the way Plex reads them"
            checked={!p.musicbrainz_release_type}
            onChange={(v) => set({ musicbrainz_release_type: !v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            Recommended for Plex. Writes one value Plex sorts albums by — <span className="mono">album</span>,{" "}
            <span className="mono">ep</span>, <span className="mono">single</span>, or{" "}
            <span className="mono">album; live</span> for a live, soundtrack, compilation, remix or demo release,
            whatever its primary type — since Plex does not read <span className="mono">ep; live</span>. Off, the
            release type is MusicBrainz's own: the primary type and every secondary type as separate values, as
            Picard writes it.
          </p>
        </div>
        <div className="field">
          <Check
            label="Mark remix editions as remixes"
            checked={!p.ignore_remix_editions}
            onChange={(v) => set({ ignore_remix_editions: !v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            An edition whose title or MusicBrainz comment says <em>remix</em> is typed as a remix even when its release
            group is not — for the remix editions MusicBrainz files beside the original album.
          </p>
        </div>
        <div className="field">
          <Check
            label="Use the original release date as the date"
            checked={p.original_date_as_date}
            onChange={(v) => set({ original_date_as_date: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            Plex and Jellyfin take an album's year from <span className="mono">DATE</span>, which is the edition's, so a
            2011 remaster of a 1977 album shows as 2011 — Jellyfin reads no original date at all. On,{" "}
            <span className="mono">DATE</span> and <span className="mono">YEAR</span> carry the date the album first came
            out. Nothing is lost: <span className="mono">ORIGINALDATE</span> keeps the original either way, and{" "}
            <span className="mono">RELEASEDATE</span> the edition's.
          </p>
        </div>
        <div className="field">
          <Check
            label="Write the edition's comment"
            checked={p.release_comment}
            onChange={(v) => set({ release_comment: v })}
          />
          <p className="muted" style={{ margin: "4px 0 0", fontSize: 12 }}>
            MusicBrainz's note on what sets an edition apart, such as <em>deluxe edition</em>, as{" "}
            <span className="mono">MUSICBRAINZ_ALBUMCOMMENT</span>. Navidrome shows it as the album's version.
          </p>
        </div>
        {naming.err && <ErrorNote message={naming.err} />}
        {naming.data && templates && (
          <NamingSection
            info={naming.data}
            templates={templates}
            onChange={(field, value) => setTemplates({ ...templates, [field]: value })}
            preview={preview.data}
          />
        )}
        <div className="modal-actions">
          <button type="button" className="btn btn-ghost btn-sm" onClick={onClose}>Cancel</button>
          <button
            className="btn btn-primary btn-sm"
            disabled={busy || !p.name || namingBlocked}
            title={namingBlocked ? "A naming template has a problem — see the message under it" : undefined}
          >
            {busy ? "Saving…" : "Save changes"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

const NAMING_FIELDS: { field: NamingField; label: string; help: string; example?: string }[] = [
  { field: "artist_folder", label: "Artist folder", help: "One per artist; holds every album." },
  {
    field: "artist_folder_conflict",
    label: "Artist folder, when another artist has it",
    help: "Used only for an artist whose folder name another artist in the library already has. Empty: the second artist is refused as a conflict.",
    example: "{Artist Name} [{Artist MbId}]",
  },
  { field: "album_folder", label: "Album folder", help: "One per album, inside the artist folder." },
  {
    field: "album_folder_conflict",
    label: "Album folder, when another edition or album has it",
    help: "Used only for a release whose folder name another release in the library already has, such as a second edition. Empty: it is refused as a conflict.",
    example: "{Album Title} ({Release Year}) [{Edition MbId}]",
  },
  { field: "media_folder", label: "Disc folder", help: "Only when an album has more than one disc of audio." },
  { field: "track_file", label: "Track file", help: "The file's own extension is kept." },
];

/**
 * The naming half of a profile: one template per level of the library layout, so a
 * template cannot change how many folders deep a file sits. The checks and the sample
 * paths come from the same Go renderer a save validates with, so the editor shows
 * exactly what a save would accept.
 */
function NamingSection({
  info,
  templates,
  onChange,
  preview,
}: {
  info: NamingInfo;
  templates: NamingTemplates;
  onChange: (field: NamingField, value: string) => void;
  preview: NamingPreview | null;
}) {
  const [showTokens, setShowTokens] = useState(false);
  const errors = preview?.check.errors ?? {};
  const warnings = preview?.check.warnings ?? {};

  return (
    <div className="stack" style={{ marginTop: 8 }}>
      <div>
        <div className="eyebrow">Naming</div>
        <p className="muted" style={{ margin: "4px 0 0", fontSize: 12, maxWidth: "68ch" }}>
          Where a file belongs under its library root. Token names follow Lidarr's, so a Lidarr naming
          format can be pasted in. Saving moves nothing.
        </p>
      </div>

      {NAMING_FIELDS.map(({ field, label, help, example }) => (
        <div className="field" key={field}>
          <label className="flabel" htmlFor={`naming-${field}`}>{label}</label>
          <input
            id={`naming-${field}`}
            className={`input mono${errors[field] ? " invalid" : ""}`}
            value={templates[field]}
            onChange={(e) => onChange(field, e.target.value)}
            placeholder={example ? `Not set — e.g. ${example}` : info.defaults[field]}
            spellCheck={false}
          />
          {errors[field] ? (
            <span className="help-err">{errors[field]}</span>
          ) : warnings[field] ? (
            <span className="help-warn">{warnings[field]}</span>
          ) : (
            <span className="dim" style={{ fontSize: 11 }}>{help}</span>
          )}
        </div>
      ))}

      <div className="field">
        <span className="flabel">Preview</span>
        <div className="diff">
          {[...(preview?.samples ?? []), ...(preview?.conflict_samples ?? [])].map((s) => (
            <div className="diffrow" key={s.label}>
              <span className="diffkey">{s.label}</span>
              <div className="diffvals">
                {s.path ? <span className="diffv same">{s.path}</span> : <span className="diffv none">{s.error ?? "—"}</span>}
              </div>
            </div>
          ))}
        </div>
      </div>

      <div>
        <button type="button" className="btn btn-ghost btn-sm" aria-expanded={showTokens} onClick={() => setShowTokens(!showTokens)}>
          {showTokens ? "Hide tokens" : "Show tokens"}
        </button>
        {showTokens && (
          <div className="tablewrap" style={{ marginTop: 8 }}>
            <table className="data">
              <thead>
                <tr><th>Token</th><th>Value</th><th>From</th></tr>
              </thead>
              <tbody>
                {info.tokens.map((t) => (
                  <tr key={t.name}>
                    <td className="mono" style={{ fontSize: 12, whiteSpace: "nowrap" }}>{t.numeric ? `{${t.name}:00}` : `{${t.name}}`}</td>
                    <td style={{ maxWidth: "48ch" }}>{t.description}</td>
                    <td className="dim" style={{ whiteSpace: "nowrap" }}>{NAMING_FIELDS.find((f) => f.field === t.field)?.label}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            {/* A footnote to the table, inside its frame: cell padding, and a hairline
                because the last row draws none. */}
            <div style={{ padding: "var(--space-4) var(--space-5)", borderTop: "1px solid var(--border)" }}>
              <p className="dim" style={{ margin: 0, fontSize: 11, maxWidth: "68ch" }}>
                A token can be used in its own folder and anything below it. Written in lower case it
                renders lower case; <span className="mono">{"{Artist.Name}"}</span> joins words with dots;{" "}
                <span className="mono">{"{ (Album Disambiguation)}"}</span> writes the brackets only when there is a value.
                A doubled brace is a literal one: <span className="mono">{"{{"}</span> writes{" "}
                <span className="mono">{"{"}</span>, so <span className="mono">{"{{{Edition MbId}}}"}</span> is the ID in braces.
              </p>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
