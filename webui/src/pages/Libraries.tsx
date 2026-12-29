import { FormEvent, useState } from "react";
import { Link } from "react-router-dom";
import { api, errMsg } from "../api";
import { useFetch } from "../hooks";
import { BPMWrite, Library, LibraryMediaServer, LoudnessStatus, Manager, MediaServer, MediaServerSections, QualityProfile, TaggerProfile, TempoStatus } from "../types";
import { EmptyState, ErrorNote, Modal, Note, Pill } from "../components/ui";
import { RecorrelateDialog } from "../components/RecorrelateDialog";
import { OrganiseDialog } from "../components/OrganiseDialog";
import { ScanDialog } from "../components/ScanDialog";
import { TempoAnalysis } from "../components/TempoAnalysis";
import { LoudnessAnalysis } from "../components/LoudnessAnalysis";
import { ProfileMismatch } from "../components/ProfileMismatch";
import { useToast } from "../toast";
import { useSetup } from "../setup";

interface Options {
  managers: Manager[];
  profiles: TaggerProfile[];
  qualityProfiles: QualityProfile[];
}

export default function Libraries() {
  const toast = useToast();
  const libs = useFetch<Library[]>(() => api.get("/libraries"));
  const managers = useFetch<Manager[]>(() => api.get("/managers"));
  const profiles = useFetch<TaggerProfile[]>(() => api.get("/tagger-profiles"));
  const qualityProfiles = useFetch<QualityProfile[]>(() => api.get("/quality-profiles"));

  const setup = useSetup();
  const [creating, setCreating] = useState(false);
  const [editing, setEditing] = useState<Library | null>(null);
  const [recorrelating, setRecorrelating] = useState<Library | null>(null);
  const [organising, setOrganising] = useState<Library | null>(null);
  const [scanAsk, setScanAsk] = useState<Library | null>(null);
  const [busy, setBusy] = useState(false);
  // Bumped whenever a library changes, so the tempo card re-reads how many libraries
  // opt in rather than contradicting the table above it.
  const [tempoVersion, setTempoVersion] = useState(0);
  const changed = () => { libs.reload(); setTempoVersion((v) => v + 1); setup.reload(); };

  const options: Options = {
    managers: managers.data ?? [],
    profiles: profiles.data ?? [],
    qualityProfiles: qualityProfiles.data ?? [],
  };
  const managerOf = (l: Library) => (l.manager_id ? options.managers.find((m) => m.id === l.manager_id) : undefined);
  const managerName = (id: string | null) => (id ? options.managers.find((m) => m.id === id)?.name : undefined);
  // Only once the managers have loaded: before that every assigned manager would read
  // as missing for a frame.
  const managerCell = (l: Library) => {
    if (!l.manager_id) {
      return (
        <span title="Files are identified only from MusicBrainz IDs already in their tags; the rest stay unmatched. Assign a manager under Edit.">
          <Pill kind="warn">No manager</Pill>
        </span>
      );
    }
    if (!managers.data) return null;
    const m = options.managers.find((x) => x.id === l.manager_id);
    if (!m) {
      return (
        <span title="The assigned manager has been deleted. Processing skips this library until it is assigned another.">
          <Pill kind="err">Manager missing</Pill>
        </span>
      );
    }
    if (!m.enabled) {
      return (
        <span title="The assigned manager is disabled. Processing skips this library until it is re-enabled or another is assigned.">
          {m.name} <Pill kind="err">Disabled</Pill>
        </span>
      );
    }
    return m.name;
  };

  // Scan at library scope. It re-derives every artist with a file here and drops this
  // library's rows whose file is gone, inline — another library's files are read but
  // never proven gone. With the disk walk ticked it is queued, like the Collection
  // page's Scan, and reports through Activity.
  const scan = async (walkDisk: boolean) => {
    const l = scanAsk;
    if (!l) return;
    setBusy(true);
    try {
      if (walkDisk) {
        await api.post(`/libraries/${l.id}/scan`, { walk_disk: true });
        toast("info", `Scan with disk walk started for ${l.name} — see Activity`);
        return;
      }
      const r = await api.post<{
        artists: number;
        owned_release_groups: number;
        files_removed: number;
        empty_reason?: string;
      }>(`/libraries/${l.id}/scan`);
      if (r.empty_reason) {
        toast("info", `Nothing to scan in ${l.name} — ${r.empty_reason}`);
      } else {
        const removed = r.files_removed > 0 ? ` — ${r.files_removed} file(s) gone from disk` : "";
        toast("ok", `Scanned ${l.name} — ${r.artists} artists, ${r.owned_release_groups} albums${removed}`);
      }
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
      setScanAsk(null);
    }
  };

  // The same four verbs the artist page offers, aimed at one library. None of
  // them cascades into another: each does what its label says and stops.
  const action = (l: Library, verb: string, started: string) => async () => {
    try {
      await api.post(`/libraries/${l.id}/${verb}`);
      toast("info", `${started} for ${l.name}`);
    } catch (e) {
      toast("err", errMsg(e));
    }
  };
  // The widest of the three re-correlate scopes — every file in the library, and every
  // manager-governed pin in it. Confirmed rather than immediate for exactly that
  // reason; the artist and album forms exist so this is not the only way to repair one
  // album.
  const recorrelate = async () => {
    if (!recorrelating) return;
    setBusy(true);
    try {
      await api.post(`/libraries/${recorrelating.id}/recorrelate`);
      toast("info", `Re-correlate started for ${recorrelating.name} — see Activity`);
      setRecorrelating(null);
    } catch (e) {
      toast("err", errMsg(e));
    } finally {
      setBusy(false);
    }
  };

  const toggle = async (l: Library) => {
    try {
      await api.put(`/libraries/${l.id}`, { enabled: !l.enabled });
      changed();
    } catch (e) {
      toast("err", errMsg(e));
    }
  };
  const remove = async (l: Library) => {
    if (!confirm(`Remove library "${l.name}"? Its files are not touched.`)) return;
    try {
      await api.del(`/libraries/${l.id}`);
      toast("ok", `Removed ${l.name}`);
      changed();
    } catch (e) {
      toast("err", errMsg(e));
    }
  };

  return (
    <div className="stack">
      <div className="page-head">
        <h1>Libraries</h1>
        <button className="btn btn-primary btn-sm" onClick={() => setCreating(true)}>Add library</button>
      </div>

      {/* Advice before the choice rather than a warning after it: a library picks its
          manager, so the manager comes first. Adding one without is still allowed. */}
      {managers.data && managers.data.length === 0 && (
        <Note kind="warn" title="Add a manager first">
          A library's manager decides which MusicBrainz release each of its files is. <Link to="/managers">Add one
          on Managers</Link> — Lidarr, or Autotaggerr's own — then come back. A library with no manager identifies
          files only from IDs already in their tags.
        </Note>
      )}
      {setup.next?.key === "process" && libs.data && libs.data.length > 0 && (
        <Note kind="ok" title="Process it">
          Press <strong>Process</strong> on a library to identify and tag its files. The first run reads every file, so
          a large library takes a while; follow it on <Link to="/activity">Activity</Link>.
        </Note>
      )}

      {libs.err && <ErrorNote message={libs.err} />}
      {!libs.err && !libs.loading && libs.data && libs.data.length === 0 && (
        <EmptyState
          icon="▤"
          message="No libraries yet — add your first music folder to start tagging."
          action={<button className="btn btn-primary btn-sm" onClick={() => setCreating(true)}>Add library</button>}
        />
      )}

      {libs.data && libs.data.length > 0 && (
        <div className="tablewrap">
          <table className="data">
            <thead>
              <tr>
                <th>Name</th>
                <th>Path</th>
                <th>Manager</th>
                <th>State</th>
                <th>Last processed</th>
                <th style={{ textAlign: "right" }}>Actions</th>
              </tr>
            </thead>
            <tbody>
              {libs.data.map((l) => (
                <tr key={l.id}>
                  <td style={{ color: "var(--text)" }}>{l.name}</td>
                  <td><span className="path">{l.path}</span></td>
                  <td>{managerCell(l)}</td>
                  <td>
                    {/* The opt-in is a fact about the library, so it is stated here rather
                        than only inside the edit form — "which of my libraries are
                        analysed?" should not take a modal per row to answer. */}
                    <div className="stack" style={{ gap: 2 }}>
                      {l.enabled ? <Pill kind="ok">Enabled</Pill> : <Pill kind="off">Disabled</Pill>}
                      {l.analyse_tempo && (
                        <span className="dim" style={{ fontSize: 11 }}>
                          Tempo analysed{l.bpm_write ? ` · BPM ${BPM_WRITE_SHORT[l.bpm_write]}` : " · BPM not written"}
                        </span>
                      )}
                      {l.analyse_loudness && (
                        <span className="dim" style={{ fontSize: 11 }}>
                          Loudness measured{l.replaygain_write ? ` · ReplayGain ${BPM_WRITE_SHORT[l.replaygain_write]}` : " · ReplayGain not written"}
                        </span>
                      )}
                    </div>
                  </td>
                  <td className="mono dim" style={{ fontSize: 11 }}>
                    {l.last_scan ? new Date(l.last_scan).toLocaleString() : "never"}
                  </td>
                  <td>
                    <div className="row" style={{ justifyContent: "flex-end" }}>
                      <button
                        className="btn btn-secondary btn-sm"
                        onClick={action(l, "process", "Processing started")}
                        title="Walk this library, resolve metadata and write tags — the full pipeline. This is what finds files added, moved or changed on disk."
                      >
                        Process
                      </button>
                      <button
                        className="btn btn-ghost btn-sm"
                        onClick={() => setScanAsk(l)}
                        title="Re-derive what you own for the artists in this library from the files already indexed, dropping this library's files that are no longer on disk. No MusicBrainz, no file writes. Optionally walks the library first to find new and moved files."
                      >
                        Scan
                      </button>
                      <button
                        className="btn btn-ghost btn-sm"
                        onClick={action(l, "refresh", "Metadata refresh started")}
                        title="Re-read MusicBrainz for everything this library's files point at, ignoring the cache. Reads only: no files are written. Anything that changed is reported, and Tag files (or the next Process) applies it."
                      >
                        Refresh metadata
                      </button>
                      <button
                        className="btn btn-ghost btn-sm"
                        onClick={action(l, "retag", "Tagging started")}
                        title="Rewrite the tags of this library's indexed files from the metadata already known. Writes tags. No disk walk, no MusicBrainz lookups."
                      >
                        Tag files
                      </button>
                      <button
                        className="btn btn-ghost btn-sm"
                        disabled={managerOf(l)?.type === "lidarr"}
                        onClick={() => setOrganising(l)}
                        title={
                          managerOf(l)?.type === "lidarr"
                            ? "Lidarr names this library's files — rename them in Lidarr."
                            : "Move files to where this library's naming templates put them. Shows every move for review first; nothing moves until you confirm."
                        }
                      >
                        Organise
                      </button>
                      <button
                        className="btn btn-ghost btn-sm"
                        style={{ color: "var(--danger-text)" }}
                        onClick={() => setRecorrelating(l)}
                        title="Ask the manager what every file in this library is, ignoring the cached answers and the unchanged-file skip, and rewrite the tags to match. The repair for a re-pointed Lidarr. Writes tags, and discards every manual pin the manager governs — the artist and album pages carry narrower forms of this."
                      >
                        Re-correlate
                      </button>
                      <button className="btn btn-ghost btn-sm" onClick={() => setEditing(l)}>Edit</button>
                      <button className="btn btn-ghost btn-sm" onClick={() => toggle(l)}>{l.enabled ? "Disable" : "Enable"}</button>
                      <button className="btn btn-ghost btn-sm" onClick={() => remove(l)} style={{ color: "var(--danger-text)" }}>Remove</button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {libs.data && libs.data.length > 0 && <TempoAnalysis version={tempoVersion} />}
      {libs.data && libs.data.length > 0 && <LoudnessAnalysis version={tempoVersion} />}

      {organising && (
        <OrganiseDialog scope={{ library_id: organising.id }} title={organising.name} onClose={() => setOrganising(null)} />
      )}

      {scanAsk && (
        <ScanDialog
          scope={`the artists with files in ${scanAsk.name}`}
          busy={busy}
          onConfirm={scan}
          onCancel={() => setScanAsk(null)}
        />
      )}

      {recorrelating && (
        <RecorrelateDialog
          scope={recorrelating.name}
          manager={managerName(recorrelating.manager_id)}
          // Pins are only cleared under a Lidarr manager, so the warning follows the
          // library's actual manager rather than being printed on every library.
          discardsPins={
            options.managers.find((m) => m.id === recorrelating.manager_id)?.type === "lidarr"
          }
          busy={busy}
          onConfirm={recorrelate}
          onCancel={() => setRecorrelating(null)}
        />
      )}

      {creating && (
        <LibraryForm
          options={options}
          onClose={() => setCreating(false)}
          onSaved={() => { setCreating(false); changed(); toast("ok", "Library added"); }}
        />
      )}
      {editing && (
        <LibraryForm
          initial={editing}
          options={options}
          onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); changed(); toast("ok", "Library saved"); }}
        />
      )}
    </div>
  );
}

function LibraryForm({ initial, options, onClose, onSaved }: { initial?: Library; options: Options; onClose: () => void; onSaved: () => void }) {
  const toast = useToast();
  const editing = !!initial;
  const [name, setName] = useState(initial?.name ?? "");
  const [path, setPath] = useState(initial?.path ?? "");
  const [managerId, setManagerId] = useState(initial?.manager_id ?? "");
  const [taggerProfileId, setTaggerProfileId] = useState(initial?.tagger_profile_id ?? "");
  // A library always names its profile; until one is picked, the form shows the one the
  // server gives a library that names none — the first by id, the oldest (IDs are
  // UUIDv7). Derived rather than seeded so the profiles can load after the form opens.
  const firstProfileId = options.profiles.map((p) => p.id).sort()[0] ?? "";
  const profileId = taggerProfileId || firstProfileId;
  const [qualityProfileId, setQualityProfileId] = useState(initial?.quality_profile_id ?? "");
  // Lidarr decides quality in its own libraries, so the choice is not offered there
  // (absent, not disabled: no edit of this library could make it apply).
  const lidarrManaged = options.managers.find((m) => m.id === managerId)?.type === "lidarr";
  const [useAcoustID, setUseAcoustID] = useState(initial?.use_acoustid ?? false);
  const [analyseTempo, setAnalyseTempo] = useState(initial?.analyse_tempo ?? false);
  const [bpmWrite, setBPMWrite] = useState<BPMWrite>(initial?.bpm_write ?? "");
  const [analyseLoudness, setAnalyseLoudness] = useState(initial?.analyse_loudness ?? false);
  const [replayGainWrite, setReplayGainWrite] = useState<BPMWrite>(initial?.replaygain_write ?? "");
  const loudness = useFetch<LoudnessStatus>(() => api.get("/loudness/status"));
  const [bpmFloor, setBPMFloor] = useState(initial?.bpm_min_confidence ?? 0);
  const [mediaServers, setMediaServers] = useState<LibraryMediaServer[]>(initial?.media_servers ?? []);
  const [busy, setBusy] = useState(false);
  // Only to say so when the server cannot act on the switch. The switch itself stays
  // live: a library can opt in before aubio is installed, and is picked up once it is.
  const tempo = useFetch<TempoStatus>(() => api.get("/tempo/status"));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      const body: Record<string, unknown> = {
        name, path, use_acoustid: useAcoustID, analyse_tempo: analyseTempo,
        bpm_write: bpmWrite, bpm_min_confidence: bpmFloor,
        analyse_loudness: analyseLoudness, replaygain_write: replayGainWrite,
        media_servers: mediaServers.map((l) => ({ media_server_id: l.media_server_id, section_key: l.section_key })),
      };
      // Null, not absent: "No manager" is a choice, and absent would keep the old one —
      // an edit back to it used to be silently ignored. The profile has no such choice:
      // absent only before the profiles have loaded, and the server then picks the same one.
      body.manager_id = managerId || null;
      if (profileId) body.tagger_profile_id = profileId;
      body.quality_profile_id = lidarrManaged ? null : qualityProfileId || null;

      if (editing) await api.put(`/libraries/${initial!.id}`, body);
      else await api.post("/libraries", { ...body, enabled: true });
      onSaved();
    } catch (e) {
      toast("err", errMsg(e));
      setBusy(false);
    }
  };

  return (
    <Modal title={editing ? `Edit ${initial!.name}` : "Add library"} onClose={onClose}>
      <form onSubmit={submit} className="stack">
        <div className="field">
          <label className="flabel">Name</label>
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="Music" autoFocus />
        </div>
        <div className="field">
          <label className="flabel">Folder path</label>
          <input className="input mono" value={path} onChange={(e) => setPath(e.target.value)} placeholder="/music" />
          <span className="dim" style={{ fontSize: 11 }}>The folder that contains your artist folders.</span>
        </div>

        <div className="field">
          <label className="flabel">Manager</label>
          <select className="select" value={managerId} onChange={(e) => setManagerId(e.target.value)}>
            <option value="">No manager</option>
            {options.managers.map((m) => (
              <option key={m.id} value={m.id}>{m.name} ({m.type}){m.enabled ? "" : " — disabled"}</option>
            ))}
          </select>
          <span className="dim" style={{ fontSize: 11 }}>Decides which MusicBrainz release each file maps to.</span>
        </div>
        {/* Allowed, because embedded tags are a legitimate source — a library tagged
            with Picard needs nothing else. But it is the setting a fresh install lands
            on without choosing it, and processing then matches little and says nothing,
            so the cost is stated where the choice is made. */}
        {!managerId && (
          <Note kind="warn" title="No manager">
            Files are identified only from MusicBrainz IDs already in their tags, and the rest stay unmatched.
            Lidarr does not write those IDs into MP3s.{" "}
            {options.managers.length === 0 ? "No manager exists yet — add one under Managers." : "Choose one above to have it decide."}
          </Note>
        )}

        {/* No metadata source or schedule here. Both were once fields on the library and
            were stored without ever being read: MusicBrainz is one process-wide client
            (Data sources), and libraries are processed on the one schedule under Settings.
            A control that changes nothing reads as a setting that does not work. */}
        <div className="field">
          <label className="flabel">Tagger profile</label>
          <select className="select" value={profileId} onChange={(e) => setTaggerProfileId(e.target.value)}>
            {options.profiles.map((p) => (
              <option key={p.id} value={p.id}>{p.name}</option>
            ))}
          </select>
        </div>

        {!lidarrManaged && (
          <div className="field">
            <label className="flabel">Quality profile</label>
            <select className="select" value={qualityProfileId} onChange={(e) => setQualityProfileId(e.target.value)}>
              <option value="">None — never ask for an upgrade</option>
              {options.qualityProfiles.map((p) => (
                <option key={p.id} value={p.id}>{p.name}</option>
              ))}
            </select>
            <span className="dim" style={{ fontSize: 11 }}>
              The quality albums here are wanted in. A wanted album held below its cutoff is marked{" "}
              <strong>Upgrade</strong> on the collection. An artist can override it.{" "}
              <Link to="/quality-profiles">Quality profiles</Link>
            </span>
          </div>
        )}

        <MediaServerLinks links={mediaServers} onChange={setMediaServers} profile={options.profiles.find((p) => p.id === profileId)} />

        <label className="row" style={{ gap: 8, cursor: "pointer" }}>
          <input type="checkbox" checked={useAcoustID} onChange={(e) => setUseAcoustID(e.target.checked)} />
          <span style={{ fontSize: 12 }}>Allow audio fingerprint identification</span>
        </label>
        <span className="dim" style={{ fontSize: 11, marginTop: -6 }}>
          Lets you identify an unmatched file from its audio when attaching it. Needs an AcoustID
          data source and fpcalc on the server; it only ever suggests, never tags on its own.
        </span>

        <label className="row" style={{ gap: 8, cursor: "pointer" }}>
          <input type="checkbox" checked={analyseTempo} onChange={(e) => setAnalyseTempo(e.target.checked)} />
          <span style={{ fontSize: 12 }}>Analyse tempo (BPM)</span>
        </label>
        <span className="dim" style={{ fontSize: 11, marginTop: -6 }}>
          Measures each file's BPM from the audio on the tempo schedule and stores it.
          {tempo.data && !tempo.data.detector_available && (
            <span style={{ color: "var(--warning-text)" }}>
              {" "}aubiotrack is not installed on the server, so nothing is analysed until it is.
            </span>
          )}
        </span>

        {/* Both halves of the feature in one place. Analysing and writing stay separate
            choices — a stored tempo is useful without touching a file — but they used to
            live on two pages, and a library analysed under a profile that wrote nothing
            looked like the feature not working. Disabled rather than hidden while analysis
            is off, so the dependency is visible. */}
        <div className="field-row lead" style={{ marginTop: -4 }}>
          <div className="field">
            <label className="flabel">Write BPM</label>
            <select
              className="select"
              value={bpmWrite}
              disabled={!analyseTempo}
              title={analyseTempo ? undefined : "Turn on tempo analysis first."}
              onChange={(e) => setBPMWrite(e.target.value as BPMWrite)}
            >
              <option value="">Don't write — store only</option>
              <option value="fill_empty">Only where the file has none</option>
              <option value="overwrite">Always, replacing what is there</option>
            </select>
          </div>
          <div className="field">
            <label className="flabel">Minimum confidence</label>
            <input
              className="input"
              type="number"
              min={0.05}
              max={1}
              step={0.05}
              disabled={!analyseTempo || !bpmWrite}
              title={!bpmWrite ? "Only applies when BPM is written." : undefined}
              value={bpmFloor > 0 ? bpmFloor : ""}
              onChange={(e) => setBPMFloor(e.target.value === "" ? 0 : Number(e.target.value))}
              placeholder={DEFAULT_BPM_MIN_CONFIDENCE.toFixed(2)}
            />
          </div>
        </div>
        <span className="dim" style={{ fontSize: 11, marginTop: -6 }}>
          Written as <span className="mono">BPM</span> in FLAC and <span className="mono">TBPM</span> in MP3,
          rounded to a whole number, by the next Process or Tag files. Confidence (0–1) is how steady the
          beat grid was: steady dance and pop measures 0.85 and up, clearly wrong readings near 0.1. It
          cannot tell half or double time from the real tempo. A BPM another tool wrote is never cleared.
        </span>

        <label className="row" style={{ gap: 8, cursor: "pointer" }}>
          <input type="checkbox" checked={analyseLoudness} onChange={(e) => setAnalyseLoudness(e.target.checked)} />
          <span style={{ fontSize: 12 }}>Analyse loudness (ReplayGain)</span>
        </label>
        <span className="dim" style={{ fontSize: 11, marginTop: -6 }}>
          Measures each track's and each album's gain with rsgain on the loudness schedule and stores it.
          {loudness.data && !loudness.data.analyser_available && (
            <span style={{ color: "var(--warning-text)" }}>
              {" "}rsgain is not installed on the server, so nothing is measured until it is.
            </span>
          )}
        </span>
        <div className="field" style={{ marginTop: -4 }}>
          <label className="flabel">Write ReplayGain</label>
          <select
            className="select"
            value={replayGainWrite}
            disabled={!analyseLoudness}
            title={analyseLoudness ? undefined : "Turn on loudness analysis first."}
            onChange={(e) => setReplayGainWrite(e.target.value as BPMWrite)}
          >
            <option value="">Don't write — store only</option>
            <option value="fill_empty">Only where the file has none</option>
            <option value="overwrite">Always, replacing what is there</option>
          </select>
        </div>
        <span className="dim" style={{ fontSize: 11, marginTop: -6 }}>
          Written as <span className="mono">REPLAYGAIN_TRACK_GAIN</span>, <span className="mono">_PEAK</span> and the
          album pair (ReplayGain 2.0, -18 LUFS) by the next Process or Tag files. Jellyfin normalises volume from the
          track gain; Plex measures loudness itself and does not need it. "Only where the file has none" keeps another
          tool's four values together rather than mixing them with ours.
        </span>

        <div className="modal-actions">
          <button type="button" className="btn btn-ghost btn-sm" onClick={onClose}>Cancel</button>
          <button className="btn btn-primary btn-sm" disabled={busy || !name || !path}>
            {busy ? "Saving…" : editing ? "Save changes" : "Add library"}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/**
 * Which media servers refresh this library's albums, and in which section of each.
 * One row per configured server, ticked to link it — the server itself is the
 * control, rather than a mode select beside a list. Absent when there are no servers:
 * a list of nothing to tick would only say so less clearly than the line it shows.
 */
function MediaServerLinks({ links, onChange, profile }: { links: LibraryMediaServer[]; onChange: (next: LibraryMediaServer[]) => void; profile?: TaggerProfile }) {
  const servers = useFetch<MediaServer[]>(() => api.get("/media-servers"));
  const linked = (id: string) => links.find((l) => l.media_server_id === id);
  const toggle = (id: string, on: boolean) =>
    onChange(on ? [...links, { media_server_id: id, section_key: "" }] : links.filter((l) => l.media_server_id !== id));
  const setSection = (id: string, key: string) =>
    onChange(links.map((l) => (l.media_server_id === id ? { ...l, section_key: key } : l)));

  if (!servers.data) return null;
  return (
    <div className="field">
      <span className="flabel">Media servers</span>
      {servers.data.length === 0 ? (
        <span className="dim" style={{ fontSize: 11 }}>
          No media server yet — add Plex or Navidrome under <Link to="/media-servers">Media servers</Link> to have albums refreshed after their tags change.
        </span>
      ) : (
        <>
          {servers.data.map((server) => {
            const link = linked(server.id);
            return (
              <div key={server.id} className="stack" style={{ gap: 4 }}>
                <label className="row" style={{ gap: 8, cursor: "pointer" }}>
                  <input type="checkbox" checked={!!link} onChange={(e) => toggle(server.id, e.target.checked)} />
                  <span>{server.name}</span>
                  {!server.enabled && <span className="dim" style={{ fontSize: 11 }}>disabled — nothing is sent while it is</span>}
                </label>
                {link && <SectionSelect server={server} value={link.section_key} onChange={(key) => setSection(server.id, key)} />}
              </div>
            );
          })}
          <span className="dim" style={{ fontSize: 11 }}>
            {servers.data.some((s) => s.type === "plex") && "Plex refreshes only the album it lists the file in, so every section is a safe default; naming one saves the search. "}
            {servers.data.some((s) => s.type === "navidrome") && "Navidrome runs a quick scan, which re-reads only folders that changed; naming the library saves it looking through the others."}
          </span>
          {profile && (
            <ProfileMismatch profile={profile} servers={servers.data.filter((s) => linked(s.id))}>
              Change it under <Link to="/tagger-profiles">Tagger profiles</Link>, or choose another above.
            </ProfileMismatch>
          )}
        </>
      )}
    </div>
  );
}

/** One linked server's sections, asked for only once it is linked. A section saved
 *  earlier stays listed even if the server cannot be asked right now. */
function SectionSelect({ server, value, onChange }: { server: MediaServer; value: string; onChange: (key: string) => void }) {
  const sections = useFetch<MediaServerSections>(() => api.get(`/media-servers/${server.id}/sections`));
  const noun = server.type === "navidrome" ? "library" : "section";
  const list = sections.data?.sections ?? [];
  return (
    <div className="stack" style={{ gap: 4, paddingLeft: 24 }}>
      <select className="select" value={value} onChange={(e) => onChange(e.target.value)} aria-label={`${server.name} ${noun}`}>
        <option value="">{noun === "library" ? "Every Navidrome library" : "Every music section"}</option>
        {list.map((s) => (
          <option key={s.key} value={s.key}>
            {s.title}{s.locations?.length ? ` — ${s.locations.join(", ")}` : ""}
          </option>
        ))}
        {value !== "" && !list.some((s) => s.key === value) && <option value={value}>{noun === "library" ? "Library" : "Section"} {value}</option>}
      </select>
      {sections.data?.error && <span className="help-warn">The server did not answer, so what it scans cannot be listed: {sections.data.error}</span>}
    </div>
  );
}

/** The server reads 0 or less as its default floor. */
const DEFAULT_BPM_MIN_CONFIDENCE = 0.5;

const BPM_WRITE_SHORT: Record<BPMWrite, string> = {
  "": "not written",
  fill_empty: "written where missing",
  overwrite: "always written",
};
