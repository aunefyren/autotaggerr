import { ReactNode } from "react";
import { MediaServer, TaggerProfile } from "../types";
import { SERVER_LABEL, profileMismatches } from "../taggerPresets";
import { Note } from "./ui";

/**
 * Says when a tagger profile makes a linked media server show something wrong. Text
 * only: saving is never blocked, because the profile decides what is written and
 * someone may want exactly this.
 */
export function ProfileMismatch({ profile, servers, children }: { profile: TaggerProfile; servers: MediaServer[]; children?: ReactNode }) {
  const mismatches = profileMismatches(profile, servers);
  if (mismatches.length === 0) return null;
  const kinds = new Set(servers.filter((s) => s.enabled).map((s) => s.type));
  return (
    <>
      {mismatches.map(({ type, problems }) => (
        <Note key={type} kind="warn" title={`${profile.name} does not suit ${SERVER_LABEL[type]}`}>
          With these settings, {SERVER_LABEL[type]}:
          <ul style={{ margin: "4px 0", paddingLeft: 18 }}>
            {problems.map((p) => (
              <li key={p.label}>
                {p.wrong}. Turn <strong>{p.on ? "on" : "off"}</strong> <em>{p.label}</em>.
              </li>
            ))}
          </ul>
          {kinds.size > 1 && "Plex and Navidrome want opposite settings here, and a file holds one set of tags, so pick the one that matters more. "}
          {children}
        </Note>
      ))}
    </>
  );
}
