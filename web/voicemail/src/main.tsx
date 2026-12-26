// The voicemail server's pages. Frame, settings form and log page are the TAS's (web/src).
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { StrictMode, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter, Route, Routes } from "react-router";
import { api } from "../../src/api";
import { Logs } from "../../src/logs";
import { Settings } from "../../src/settings";
import "../../src/style.css";
import { LiveLog, PageHead, Panel, Pill, RateChart, Shell, Tile, fmt, since, useRate } from "../../src/ui";
import type { components } from "./api.gen";
import { Mailboxes, OneMailbox } from "./mailboxes";

type Status = components["schemas"]["VoicemailStatus"];

function Overview({ s, rates }: { s: Status; rates: number[] }) {
  const rows: [string, string | number][] = [
    ["Version", s.version],
    ["Started", new Date(s.started_at).toLocaleString()],
    ["SIP address", s.sip_listen],
    ["Calls answered", s.calls],
    ["Requests refused", s.refused],
    ["Messages recorded", s.recorded],
    ["Callers who left no message", s.too_short],
    ["Callers who found the mailbox full", s.full],
    ["Recordings that could not be written", s.not_saved],
    ["Mailboxes opened by their users", s.logins],
    ["Wrong PINs", s.wrong_pin],
    ["Wrong PINs that blocked, or while blocked", s.blocked],
    ["Message waiting SMS sent", s.sms.sent],
    ["Message waiting SMS refused by the SMSC", s.sms.refused],
    ["Users still to be told by SMS", s.sms.waiting],
    ["Visual voicemail: users who have it on", s.visual.users],
    ["Visual voicemail: SMS from phones", s.visual.requests],
    ["Visual voicemail: status SMS sent", s.visual.answered],
    ["Visual voicemail: news SMS sent", s.visual.sent],
    ["Visual voicemail: SMS given up", s.visual.lost],
    ["Visual voicemail: phones still to be told", s.visual.waiting],
    ["IMAP connections open", s.visual.sessions],
    ["IMAP logins", s.visual.logins],
    ["IMAP logins refused", s.visual.logins_refused],
    ["Messages deleted because of their age", s.expired],
    ["UDP messages", s.sip.udp_messages],
    ["TCP messages", s.sip.tcp_messages],
    ["Messages that could not be read", s.sip.parse_errors],
    ["TCP connections open", s.sip.tcp_open],
    ["TCP connections refused", s.sip.tcp_refused],
  ];
  const smsc = s.sms.enabled || s.visual.enabled;
  return (
    <>
      <PageHead title="Voicemail overview" sub={`${s.sip_listen} · up ${since(s.started_at)}`} />
      {s.not_saved > 0 && (
        <p role="alert">
          {s.not_saved === 1 ? "1 recording was" : `${fmt(s.not_saved)} recordings were`} lost since the start: writing to the disk failed. Look at the
          disk and the log.
        </p>
      )}
      <div className="tiles">
        <Tile label="Mailboxes" value={fmt(s.mailboxes)} />
        <Tile label="Messages kept" value={fmt(s.messages)} note={`${fmt(s.recorded)} recorded since the start`} />
        <Tile label="Calls now" value={fmt(s.active)} note={`${fmt(s.calls)} answered · ${fmt(s.refused)} requests refused`} />
        <Tile
          label="Mailbox full"
          value={fmt(s.full)}
          tone={s.full > 0 ? "warn" : undefined}
          note="callers who could leave no message"
        />
        <Tile label="Phones subscribed" value={fmt(s.subscribed)} note="to message waiting" />
        {s.visual.enabled && (
          <Tile label="Visual voicemail" value={fmt(s.visual.users)} note={`users · ${fmt(s.visual.sessions)} reading now`} />
        )}
        <Tile label="Wrong PINs" value={fmt(s.wrong_pin)} tone={s.blocked > 0 ? "warn" : undefined} note={`${fmt(s.blocked)} blocked`} />
      </div>
      <div className="row2">
        <Panel title="Traffic" wide>
          <RateChart rates={rates} label="SIP messages per second (UDP and TCP)" />
        </Panel>
        <Panel title="Connections">
          <ul className="neighbours">
            {s.diameter.length === 0 && (
              <li>
                <span>HSS (Sh)</span>
                <Pill tone="idle">off</Pill>
              </li>
            )}
            {s.diameter.map((d) => (
              <li key={d.name}>
                <span>
                  HSS (Sh) via <span className="mono">{d.name}</span>
                  {d.remote && <span className="muted"> · {d.remote}</span>}
                </span>
                <Pill tone={d.state === "OPEN" ? "ok" : "bad"}>{d.state}</Pill>
              </li>
            ))}
            <li>
              <span>
                SMSC (SMPP)
                {s.sms.waiting + s.visual.waiting > 0 && <span className="muted"> · {fmt(s.sms.waiting + s.visual.waiting)} to be told</span>}
              </span>
              <Pill tone={!smsc ? "idle" : s.sms.connected || s.visual.connected ? "ok" : "bad"}>
                {!smsc ? "off" : s.sms.connected || s.visual.connected ? "connected" : "not connected"}
              </Pill>
            </li>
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

const pages = [
  { to: "/", label: "Overview" },
  { to: "/mailboxes", label: "Mailboxes" },
  { to: "/settings", label: "Settings" },
  { to: "/logs", label: "Logs" },
];

function App() {
  const { data, error, dataUpdatedAt } = useQuery({
    queryKey: ["status"],
    queryFn: () => api<Status>("GET", "/api/v1/status"),
    refetchInterval: 5000,
  });
  const rates = useRate(data ? data.sip.udp_messages + data.sip.tcp_messages : undefined, dataUpdatedAt);
  const page = (title: string, el: ReactNode) => (
    <>
      <PageHead title={title} />
      {el}
    </>
  );
  return (
    <Shell
      role="Voicemail"
      host={data?.sip_listen}
      version={data ? `${data.version} · built ${data.build_date}` : undefined}
      pages={data ? pages : []}
      live={error ? false : data ? true : undefined}
    >
      {error && <p role="alert">Cannot reach the server: {error.message}</p>}
      {data && (
        <Routes>
          <Route path="/" element={<Overview s={data} rates={rates} />} />
          <Route path="/mailboxes" element={<Mailboxes />} />
          <Route path="/mailboxes/:id" element={<OneMailbox listening={data.api_listening} />} />
          <Route path="/settings" element={page("Settings", <Settings />)} />
          <Route path="/logs" element={page("Logs", <Logs word="voicemail" label="Voicemail only" />)} />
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
