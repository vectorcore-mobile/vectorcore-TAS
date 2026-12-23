// The Conferences page: the conferences in progress (CONF, TS 24.605), who is
// in them and whether audio arrives, and ending one by hand.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { api } from "./api";
import type { components } from "./api.gen";
import { codecText, silent, statusText, who } from "./conference";
import { Panel, Pill, fmt, since } from "./ui";

type List = components["schemas"]["ConferenceList"];
type Conference = components["schemas"]["ConferenceInfo"];

const path = "/api/v1/conferences";

export function Conferences() {
  const { data, error, dataUpdatedAt } = useQuery({ queryKey: ["conferences"], queryFn: () => api<List>("GET", path), refetchInterval: 2000 });
  const seen = useReceived(data, dataUpdatedAt);
  if (error) return <p role="alert">Cannot read the conferences: {error.message}</p>;
  if (!data) return null;
  if (!data.enabled)
    return (
      <p>
        Conference calls are off. Switch on <code>mmtel.conference.enabled</code> in the settings and restart the TAS.
      </p>
    );
  return (
    <>
      <p className="muted">
        Up to {data.max_parties} parties, the creator included.{" "}
        {data.end_when_creator_leaves ? "A conference ends when its creator leaves." : "A conference goes on when its creator leaves."} Updates
        every 2 seconds.
      </p>
      {data.conferences.length === 0 && <p>No conference in progress.</p>}
      {data.conferences.map((c) => (
        <One key={c.id} c={c} seen={seen} />
      ))}
    </>
  );
}

// The packets received from each party at the reading before this one. A reading
// less than a second after the last (ending a conference reads again at once)
// is too soon to compare with, and is left out.
function useReceived(data: List | undefined, at: number): Map<string, number> {
  const kept = useRef({ at: 0, now: new Map<string, number>(), before: new Map<string, number>() });
  const k = kept.current;
  const now = new Map((data?.conferences ?? []).flatMap((c) => c.parties.map((p) => [`${c.id} ${p.uri}`, p.audio.received] as const)));
  const next = at - k.at >= 1000;
  const before = next ? k.now : k.before;
  useEffect(() => {
    if (next) kept.current = { at, now, before };
  });
  return before;
}

function One({ c, seen }: { c: Conference; seen: Map<string, number> }) {
  const client = useQueryClient();
  const end = useMutation({
    mutationFn: () => api<void>("DELETE", `${path}/${encodeURIComponent(c.id)}`),
    onSettled: () => client.invalidateQueries({ queryKey: ["conferences"] }),
  });
  const creator = c.parties.find((p) => p.creator);
  const title = creator ? `Conference of ${who(creator.uri)}` : "Conference (its creator has left)";
  return (
    <Panel
      title={title}
      wide
      aside={
        <button
          className="danger"
          disabled={end.isPending}
          onClick={() => confirm(`End this conference? All ${c.parties.length} parties are hung up.`) && end.mutate()}
        >
          End conference
        </button>
      }
    >
      <p className="muted">
        Started {new Date(c.created).toLocaleTimeString()}, {since(c.created)} ago · <span className="mono">{c.id}</span>
      </p>
      <div className="conf-table">
        <table>
          <thead>
            <tr>
              <th>Party</th>
              <th>Status</th>
              <th>Codec</th>
              <th>Packets from / to</th>
              <th>Lost / late</th>
              <th>Jitter</th>
            </tr>
          </thead>
          <tbody>
            {c.parties.map((p, i) => (
              <tr key={`${p.uri} ${i}`}>
                <td title={p.uri}>
                  {who(p.uri)} {p.creator && <span className="badge">creator</span>}
                </td>
                <td>
                  <Pill tone={p.status === "connected" ? "ok" : p.status === "on-hold" ? "idle" : "warn"}>{statusText[p.status]}</Pill>
                  {silent(p, seen.get(`${c.id} ${p.uri}`)) && <span className="badge" title="Nothing since the last update. Normal while the party is quiet or muted: phones may stop sending in silence. A fault if it stays while they speak.">no audio arriving</span>}
                </td>
                <td>{codecText(p.audio.codec)}</td>
                <td>
                  {fmt(p.audio.received)} / {fmt(p.audio.sent)}
                </td>
                <td>
                  {fmt(p.audio.lost)} / {fmt(p.audio.late)}
                </td>
                <td>{p.audio.jitter_ms} ms</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {end.error && <p role="alert">Not ended: {end.error.message}</p>}
    </Panel>
  );
}
