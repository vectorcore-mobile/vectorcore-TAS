// The Charging page: the OCS as the TAS sees it, and the charged calls in
// progress (Ro, TS 32.299).
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import type { components } from "./api.gen";
import { allowed, clock, ocsState, talked, type Charging } from "./charging";
import { who } from "./conference";
import { Panel, Pill, Tile, fmt } from "./ui";

type List = components["schemas"]["ChargedCalls"];

const at = (t?: string) => (t ? new Date(t).toLocaleString() : "never since the start");

export function ChargedCalls({ s }: { s: Charging }) {
  const { data, error, dataUpdatedAt } = useQuery({
    queryKey: ["charging"],
    queryFn: () => api<List>("GET", "/api/v1/charging"),
    refetchInterval: 2000,
    enabled: s.enabled,
  });
  if (!s.enabled)
    return (
      <p>
        Charging is off. Switch on <code>charging.enabled</code> in the settings and restart the TAS.
      </p>
    );
  const ocs = ocsState(s);
  return (
    <>
      <div className="tiles">
        <Tile label="Calls charged" value={fmt(s.calls)} note={`${fmt(s.active)} in progress`} />
        <Tile label="Calls refused" value={fmt(s.refused)} note="no credit, no account or no answer from the OCS" />
        <Tile label="Calls ended by charging" value={fmt(s.stopped)} note="credit used up, or no answer from the OCS" />
        <Tile
          label="Calls not charged"
          value={fmt(s.uncharged)}
          tone={s.uncharged > 0 ? "warn" : undefined}
          note="went on although the OCS did not answer"
        />
      </div>
      <Panel title="OCS" wide aside={<Pill tone={ocs.tone}>{ocs.text}</Pill>}>
        <p>
          Last answer: {at(s.last_answer)}
          {s.ocs && (
            <>
              {" "}
              from <span className="mono">{s.ocs}</span>
            </>
          )}
        </p>
        <p>
          Last request without an answer: {at(s.last_failure)} ({fmt(s.ocs_failures)} in all)
        </p>
        <p className="muted">The TAS knows the OCS by its answers to calls, so this changes only when a call is made or goes on.</p>
      </Panel>
      <Panel title="Calls in progress" wide>
        {error && <p role="alert">Cannot read the calls: {error.message}</p>}
        {data && data.calls.length === 0 && <p>No charged call in progress.</p>}
        {data && data.calls.length > 0 && (
          <div className="conf-table">
            <table>
              <thead>
                <tr>
                  <th>Who pays</th>
                  <th>To</th>
                  <th>Status</th>
                  <th>Time</th>
                  <th>Allowed so far</th>
                </tr>
              </thead>
              <tbody>
                {data.calls.map((c) => (
                  <tr key={c.id}>
                    <td title={`${c.payer}\n${c.session}`}>
                      {who(c.payer)} {c.forwarding && <span className="badge">forwarded the call</span>}
                    </td>
                    <td title={c.to}>{who(c.to)}</td>
                    <td>
                      <Pill tone={c.answered ? "ok" : "idle"}>{c.answered ? "talking" : "not answered yet"}</Pill>
                    </td>
                    <td>{c.answered ? clock(talked(c, dataUpdatedAt)) : ""}</td>
                    <td>{allowed(c)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Panel>
    </>
  );
}
