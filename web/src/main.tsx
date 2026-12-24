import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { StrictMode, useState, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter, Route, Routes } from "react-router";
import type { components } from "./api.gen";
import { Forwarding } from "./cdiv";
import { ChargedCalls } from "./chargedcalls";
import { ocsState } from "./charging";
import { Conferences } from "./conferences";
import { Settings } from "./settings";
import { LiveLog, PageHead, Panel, Pill, RateChart, Shell, Tile, fmt, levelClass, since, useRate } from "./ui";
import "./style.css";

type Status = components["schemas"]["TASStatus"];
type LogLine = components["schemas"]["LogLine"];

async function getStatus(): Promise<Status> {
  const r = await fetch("/api/v1/status");
  if (!r.ok) throw new Error(`Server answered ${r.status}`);
  return r.json();
}

async function getLogs(): Promise<LogLine[]> {
  const r = await fetch("/api/v1/logs");
  if (!r.ok) throw new Error(`Server answered ${r.status}`);
  return r.json();
}

const useStatus = () => useQuery({ queryKey: ["status"], queryFn: getStatus, refetchInterval: 5000 });

const sipTotal = (s: Status) => s.sip.udp_messages + s.sip.tcp_messages;

const onOff = (on: boolean) => <Pill tone={on ? "ok" : "idle"}>{on ? "on" : "off"}</Pill>;

function Overview({ s, rates }: { s: Status; rates: number[] }) {
  const rows: [string, string | number][] = [
    ["Version", s.version],
    ["Started", new Date(s.started_at).toLocaleString()],
    ["SIP address", s.sip_listen],
    ["Requests", s.requests],
    ["OPTIONS answered", s.options],
    ["Requests refused here", s.rejected],
    ["Local numbering: translated", s.numbering.translated],
    ["Local numbering: passed on unchanged", s.numbering.not_translated],
    ["Call forwarding: forwarded", s.mmtel.diverted],
    ["Call forwarding: refused at the limit", s.mmtel.divert_refused],
    ["Call forwarding: HSS not reached in time", s.mmtel.hss_unavailable],
    ["Barring: incoming calls (603)", s.mmtel.icb_rejected],
    ["Barring: anonymous calls (433)", s.mmtel.acr_rejected],
    ["Barring: outgoing calls and forwarding targets (603)", s.mmtel.ocb_rejected],
    ["Call waiting: calls that waited", s.mmtel.calls_waiting],
    ["Conferences: in progress", s.conference.active],
    ["Conferences: created", s.conference.created],
    ["Conferences: requests refused", s.conference.refused],
    ["Conferences: parties brought in", s.conference.joined],
    ["Conferences: parties not reached", s.conference.not_joined],
    ["Announcements: played", s.announcements.played],
    ["Announcements: ended early", s.announcements.stopped],
    ["Announcements: not played", s.announcements.skipped],
    ["Charging: calls in progress", s.charging.active],
    ["Charging: calls let through", s.charging.calls],
    ["Charging: calls refused", s.charging.refused],
    ["Charging: calls ended by the credit or the OCS", s.charging.stopped],
    ["Charging: calls that went on uncharged", s.charging.uncharged],
    ["Charging: requests the OCS did not answer", s.charging.ocs_failures],
    ["Users held (subscribed in the HSS)", s.mmtel.held_users],
    ["UDP messages", s.sip.udp_messages],
    ["TCP messages", s.sip.tcp_messages],
    ["Messages refused", s.sip.parse_errors],
    ["TCP connections open", s.sip.tcp_open],
    ["TCP connections refused", s.sip.tcp_refused],
  ];
  const ocs = ocsState(s.charging);
  const behind = [s.mmtel.enabled && "HSS (Sh)", s.charging.enabled && "OCS (Ro)"].filter((x) => x).join(" and ") || "Diameter";
  return (
    <>
      <PageHead title="TAS overview" sub={`${s.sip_listen} · up ${since(s.started_at)}`} />
      <div className="tiles">
        <Tile label="Requests" value={fmt(s.requests)} note={`${fmt(s.options)} OPTIONS · ${fmt(s.rejected)} refused here`} />
        <Tile
          label="Numbers translated"
          value={fmt(s.numbering.translated)}
          note={`${fmt(s.numbering.not_translated)} passed on unchanged`}
        />
        <Tile
          label="Calls forwarded"
          value={fmt(s.mmtel.diverted)}
          tone={s.mmtel.divert_refused > 0 ? "warn" : undefined}
          note={`${fmt(s.mmtel.divert_refused)} refused at the diversion limit`}
        />
        <Tile
          label="Calls barred"
          value={fmt(s.mmtel.icb_rejected + s.mmtel.acr_rejected + s.mmtel.ocb_rejected)}
          note={`${fmt(s.mmtel.icb_rejected)} incoming, ${fmt(s.mmtel.acr_rejected)} anonymous, ${fmt(s.mmtel.ocb_rejected)} outgoing`}
        />
        {s.conference.enabled && (
          <Tile
            label="Conferences now"
            value={fmt(s.conference.active)}
            note={`${fmt(s.conference.created)} created · ${fmt(s.conference.not_joined)} parties not reached`}
          />
        )}
        {s.charging.enabled && (
          <Tile
            label="Calls charged"
            value={fmt(s.charging.calls)}
            tone={s.charging.uncharged > 0 ? "warn" : undefined}
            note={`${fmt(s.charging.active)} now · ${fmt(s.charging.refused)} refused · ${fmt(s.charging.uncharged)} not charged`}
          />
        )}
        <Tile label="Messages refused" value={fmt(s.sip.parse_errors)} tone={s.sip.parse_errors > 0 ? "warn" : undefined} note="could not be read" />
      </div>
      <div className="row2">
        <Panel title="Traffic" wide>
          <RateChart rates={rates} label="SIP messages per second (UDP and TCP)" />
        </Panel>
        <Panel title="Modules">
          <ul className="neighbours">
            <li>
              <span>Local numbering</span>
              {onOff(s.numbering.enabled)}
            </li>
            <li>
              <span>MMTel: call forwarding, barring</span>
              {onOff(s.mmtel.enabled)}
            </li>
            <li>
              <span>Conference calls</span>
              {onOff(s.conference.enabled)}
            </li>
            <li>
              <span>Announcements</span>
              {onOff(s.announcements.enabled)}
            </li>
            <li>
              <span>Charging</span>
              {onOff(s.charging.enabled)}
            </li>
            {s.charging.enabled && (
              <li>
                <span>OCS</span>
                <Pill tone={ocs.tone}>{ocs.text}</Pill>
              </li>
            )}
            {s.diameter.map((d) => (
              <li key={d.name}>
                <span>
                  {behind} via <span className="mono">{d.name}</span>
                  {d.remote && <span className="muted"> · {d.remote}</span>}
                </span>
                <Pill tone={d.state === "OPEN" ? "ok" : "bad"}>{d.state}</Pill>
              </li>
            ))}
          </ul>
        </Panel>
      </div>
      <LiveLog />
      <details className="panel wide counters">
        <summary>All counters</summary>
        <dl>
          {rows.map(([k, v]) => (
            <div key={k}>
              <dt>{k}</dt>
              <dd>{v}</dd>
            </div>
          ))}
        </dl>
      </details>
    </>
  );
}

// Each record as one line of text, for the filter.
const lineText = (l: LogLine) => `${l.level} ${l.message} ${l.fields.map((f) => `${f.key}=${f.value}`).join(" ")}`.toLowerCase();

function Logs() {
  const [paused, setPaused] = useState(false);
  const [filter, setFilter] = useState("");
  const { data, error } = useQuery({ queryKey: ["logs"], queryFn: getLogs, refetchInterval: paused ? false : 2000 });
  if (error) return <p role="alert">Cannot read the logs: {error.message}</p>;
  if (!data) return null;
  const words = filter.toLowerCase().split(/\s+/).filter((w) => w);
  const lines = [...data].reverse().filter((l) => words.every((w) => lineText(l).includes(w))); // newest first
  return (
    <>
      <p className="logs-bar">
        <span>
          {paused ? "Paused." : "Updates every 2 seconds."} {words.length ? `${lines.length} of the` : "The"} {data.length} most recent
          records, newest first.
        </span>
        <input
          type="search"
          placeholder="Filter, e.g. cdiv or a Call-ID"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          aria-label="Filter the records"
        />
        <button onClick={() => setFilter(filter === "cdiv" ? "" : "cdiv")}>{filter === "cdiv" ? "All records" : "Call forwarding only"}</button>
        <button onClick={() => setPaused(!paused)}>{paused ? "Resume" : "Pause"}</button>
      </p>
      {lines.length === 0 ? (
        <p>No records{words.length ? " match the filter" : " yet"}.</p>
      ) : (
        <table className="logs">
          <thead>
            <tr>
              <th>Time</th>
              <th>Level</th>
              <th>Message</th>
              <th>Details</th>
            </tr>
          </thead>
          <tbody>
            {lines.map((l, i) => (
              <tr key={`${l.time}-${lines.length - i}`}>
                <td>{new Date(l.time).toLocaleTimeString()}</td>
                <td>
                  <span className={`level ${levelClass(l.level)}`}>{l.level}</span>
                </td>
                <td>{l.message}</td>
                <td>
                  {l.fields.map((f) => (
                    <span key={f.key} className="field">
                      {f.key}=<code>{f.value}</code>
                    </span>
                  ))}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function App() {
  const { data, error, dataUpdatedAt } = useStatus();
  // Kept here, above the pages, so that the traffic history survives moving
  // between pages (it is still lost on a reload: the server keeps none).
  const rates = useRate(data ? sipTotal(data) : undefined, dataUpdatedAt);
  const pages = data
    ? [
        { to: "/", label: "Overview" },
        { to: "/forwarding", label: "Forwarding and barring" },
        { to: "/conferences", label: "Conferences" },
        { to: "/charging", label: "Charging" },
        { to: "/settings", label: "Settings" },
        { to: "/logs", label: "Logs" },
      ]
    : [];
  const page = (title: string, el: ReactNode) => (
    <>
      <PageHead title={title} />
      {el}
    </>
  );
  return (
    <Shell
      role="TAS"
      host={data?.sip_listen}
      version={data ? `${data.version} · built ${data.build_date}` : undefined}
      pages={pages}
      live={error ? false : data ? true : undefined}
    >
      {error && <p role="alert">Cannot reach the server: {error.message}</p>}
      {data && (
        <Routes>
          <Route path="/" element={<Overview s={data} rates={rates} />} />
          <Route path="/forwarding" element={page("Call forwarding and barring", <Forwarding enabled={data.mmtel.enabled} voicemail={data.mmtel.voicemail} defaults={data.mmtel.voicemail_defaults} />)} />
          <Route path="/conferences" element={page("Conference calls", <Conferences />)} />
          <Route path="/charging" element={page("Charging", <ChargedCalls s={data.charging} />)} />
          <Route path="/settings" element={page("Settings", <Settings />)} />
          <Route path="/logs" element={page("Logs", <Logs />)} />
          <Route path="*" element={<p>Page not found.</p>} />
        </Routes>
      )}
    </Shell>
  );
}

const queryClient = new QueryClient();

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <App />
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>,
);
