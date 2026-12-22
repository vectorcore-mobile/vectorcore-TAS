// The Forwarding and barring page: each user's communication diversion (TS
// 24.604 §4.9), barring (TS 24.611 §4.9) and call waiting (TS 24.615 §4.8)
// settings, in the simservs document
// of TS 24.623, as forms over the XML document, and trials of what the TAS
// would do for a call.
//
// The settings are kept in the HSS (Sh repository data, TS 29.364;
// docs/plans/m2-sh.md). Sh cannot list users, so a user is opened by number
// or SIP URI (decision 3). The XML document stays the source of truth: the
// form changes only the parts it shows, so rules of other shapes and the
// options of forward-to are kept as they are, and so is OIR,
// which phones set over XCAP (docs/plans/m2.2-xcap.md decision 3).
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import type { components } from "./api.gen";
import { editBarring, programmes, readBarring, type BarringEdit, type BarringForm, type Dir } from "./barring";
import { asTarget, asUser, edit, empty, kinds, problems, readForm, type Edit, type Form, type Kind } from "./simservs";
import { Panel, Pill } from "./ui";
import { editWaiting, readWaiting } from "./waiting";

type Doc = components["schemas"]["SimservsDoc"];
type Trial = components["schemas"]["SimservsTrial"];
type Try = components["schemas"]["SimservsTry"];
type BTrial = components["schemas"]["BarringTrial"];
type BTry = components["schemas"]["BarringTry"];

const enc = encodeURIComponent;

async function api<T>(method: string, path: string, body?: unknown, ifMatch?: string): Promise<T> {
  const h: Record<string, string> = {};
  if (body !== undefined) h["Content-Type"] = "application/json";
  if (ifMatch) h["If-Match"] = ifMatch;
  const r = await fetch(path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
  if (r.status === 204) return undefined as T;
  const b = await r.json().catch(() => null);
  if (!r.ok) {
    const e = new Error(b?.detail ?? `Server answered ${r.status}`) as Error & { status: number };
    e.status = r.status;
    throw e;
  }
  return b as T;
}

export function Forwarding({
  enabled,
  voicemail,
  defaults,
}: {
  enabled: boolean;
  voicemail?: string;
  defaults?: string[] | null;
}) {
  const [user, setUser] = useState<string | null>(null);
  const [typed, setTyped] = useState("");
  // Users opened in this window (the HSS cannot list them).
  const [list, setList] = useState<string[]>([]);
  const add = () => {
    const u = asUser(typed);
    if (u) {
      setUser(u);
      setList((l) => (l.includes(u) ? l : [u, ...l]));
      setTyped("");
    }
  };
  return (
    <>
      <p>
        Each user's call forwarding, barring and call waiting settings, kept in the HSS. Phones can change forwarding and call
        waiting over XCAP; barring is set here only. Open a user by number or SIP URI. Changes apply from the next call; changes made in the HSS reach the TAS by Sh notification.{" "}
        {!enabled && <Pill tone="warn">the mmtel module is off: calls are not forwarded or barred (Settings: mmtel)</Pill>}
      </p>
      {enabled && voicemail && (
        <p>
          Voicemail: <code>{voicemail}</code>.{" "}
          {defaults?.length ? (
            <>
              Every user forwards to it on <b>{defaults.join(", ")}</b> unless their own settings have a rule for that
              condition (Settings: mmtel.voicemail.defaults).
            </>
          ) : (
            <>No default forwarding to it (Settings: mmtel.voicemail.defaults).</>
          )}
        </p>
      )}
      <div className="fw">
        <Panel title="Users">
          <form
            className="fw-add"
            onSubmit={(e) => {
              e.preventDefault();
              add();
            }}
          >
            <input
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              placeholder="+15550100 or sip:…"
              aria-label="User to open: a number or a SIP URI"
            />
            <button type="submit" disabled={!asUser(typed)}>
              Open
            </button>
          </form>
          {list.length === 0 && <p className="muted">Users you open are listed here, in this window only.</p>}
          <ul className="fw-users">
            {list.map((u) => (
              <li key={u}>
                <button className={u === user ? "sel mono" : "mono"} onClick={() => setUser(u)}>
                  {u}
                </button>
              </li>
            ))}
          </ul>
        </Panel>
        {user ? <Editor key={user} user={user} onGone={() => setUser(null)} /> : <p className="muted">Open a user by number or SIP URI.</p>}
      </div>
    </>
  );
}

function Editor({ user, onGone }: { user: string; onGone: () => void }) {
  const qc = useQueryClient();
  const q = useQuery({
    queryKey: ["simservs", user],
    queryFn: async () => {
      try {
        return await api<Doc>("GET", `/api/v1/simservs/${enc(user)}`);
      } catch (e) {
        if ((e as { status?: number }).status === 404 && /no settings/.test((e as Error).message)) return null; // no settings yet
        throw e;
      }
    },
    refetchOnWindowFocus: false,
  });
  const saved = q.data?.document ?? "";
  const [xml, setXml] = useState<string | null>(null);
  const [tab, setTab] = useState<"form" | "barring" | "waiting" | "xml">("form");
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  useEffect(() => {
    if (q.data !== undefined && xml === null) setXml(q.data?.document ?? "");
  }, [q.data, xml]);

  const draft = xml ?? saved;
  const dirty = xml !== null && xml !== saved;
  const parsed = useMemo((): { form?: Form; barring?: BarringForm; waiting?: ReturnType<typeof readWaiting>; error?: string } => {
    try {
      return { form: readForm(draft.trim() ? draft : empty), barring: readBarring(draft), waiting: readWaiting(draft) };
    } catch (e) {
      return { error: (e as Error).message };
    }
  }, [draft]);
  const apply = (f: () => string) => {
    try {
      setXml(f());
      setMsg(null);
    } catch (err) {
      setMsg({ ok: false, text: (err as Error).message });
    }
  };

  const change = (e: Edit) => apply(() => edit(draft, e));
  const bar = (e: BarringEdit) => apply(() => editBarring(draft, e));

  const save = useMutation({
    mutationFn: () => api<Doc>("PUT", `/api/v1/simservs/${enc(user)}`, { document: draft }, q.data?.etag ?? undefined),
    onSuccess: (d) => {
      qc.setQueryData(["simservs", user], d);
      setXml(d.document);
      setMsg({ ok: true, text: "Saved. The next call uses these settings." });
      qc.invalidateQueries({ queryKey: ["simservs"], exact: true });
    },
    onError: (e: Error & { status?: number }) =>
      setMsg({
        ok: false,
        text:
          e.status === 412
            ? "The settings changed since you opened them (in the HSS, by the phone, or in another window). Reload to see them; your changes are lost on reload."
            : e.status === 403
              ? "The operator has not authorized this service for the user in the HSS: " + e.message
              : e.message,
      }),
  });
  const remove = useMutation({
    mutationFn: () => api<void>("DELETE", `/api/v1/simservs/${enc(user)}`, undefined, q.data?.etag),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ["simservs"] });
      onGone();
    },
    onError: (e: Error) => setMsg({ ok: false, text: e.message }),
  });

  if (q.error) return <p role="alert">Cannot read the settings: {q.error.message}</p>;
  if (q.data === undefined) return null;
  const f = parsed.form;
  const issues = f ? problems(f) : [];
  return (
    <div className="fw-main">
      <Panel
        title={user}
        aside={
          <span className="fw-tabs">
            {q.data === null && <Pill tone="idle">no settings in the HSS yet</Pill>}
            {dirty && <Pill tone="warn">not saved</Pill>}
            <button className={tab === "form" ? "sel" : ""} onClick={() => setTab("form")}>
              Forwarding
            </button>
            <button className={tab === "barring" ? "sel" : ""} onClick={() => setTab("barring")}>
              Barring
            </button>
            <button className={tab === "waiting" ? "sel" : ""} onClick={() => setTab("waiting")}>
              Call waiting
            </button>
            <button className={tab === "xml" ? "sel" : ""} onClick={() => setTab("xml")}>
              XML
            </button>
          </span>
        }
        wide
      >
        {tab === "xml" ? (
          <textarea
            className="fw-xml mono"
            value={draft}
            spellCheck={false}
            onChange={(e) => {
              setXml(e.target.value);
              setMsg(null);
            }}
            placeholder="A simservs document (TS 24.623 §6.2)"
            aria-label="The simservs XML document"
          />
        ) : !f ? (
          <p role="alert">The XML cannot be read, so the forms cannot show it: {parsed.error}. Correct it in the XML tab.</p>
        ) : tab === "barring" ? (
          <BarringView f={parsed.barring!} parts={q.data?.barring} change={bar} />
        ) : tab === "waiting" ? (
          <WaitingView
            w={parsed.waiting!}
            told={q.data?.cw_notify_caller}
            change={(on) => apply(() => editWaiting(draft, on))}
          />
        ) : (
          <>
            {q.data && <OperatorPill op={q.data.operator} />}
            <FormView f={f} change={change} />
          </>
        )}
        {msg && <p className={msg.ok ? "ok fw-msg" : "fw-msg"} role={msg.ok ? undefined : "alert"}>{msg.text}</p>}
        {issues.length > 0 && (
          <ul className="fw-issues">
            {issues.map((i) => (
              <li key={i}>{i}</li>
            ))}
          </ul>
        )}
        <div className="fw-actions">
          <button onClick={() => save.mutate()} disabled={!dirty || !f || issues.length > 0 || save.isPending}>
            Save
          </button>
          <button
            onClick={() => {
              setXml(saved);
              setMsg(null);
            }}
            disabled={!dirty}
          >
            Undo changes
          </button>
          <button
            onClick={() => {
              setXml(null);
              setMsg(null);
              q.refetch();
            }}
          >
            Reload
          </button>
          {q.data && (
            <button
              className="danger"
              onClick={() =>
                confirm(`Remove the call forwarding settings of ${user}? Barring, call waiting and the operator's part in the HSS stay.`) && remove.mutate()
              }
              disabled={remove.isPending}
            >
              Remove forwarding settings
            </button>
          )}
          {q.data && <span className="muted fw-meta">HSS sequence number {q.data.etag}</span>}
        </div>
      </Panel>
      {tab === "barring" ? (
        <TryBarring user={user} dirty={dirty} />
      ) : tab === "waiting" ? null : (
        <TryPanel user={user} dirty={dirty} saved={q.data !== null} />
      )}
    </div>
  );
}

// OperatorPill shows the operator part of call forwarding in the HSS (TS
// 29.364 §7.2.8.2).
function OperatorPill({ op }: { op: Doc["operator"] }) {
  if (!op.present) return <Pill tone="idle">no operator part: Settings mmtel.cdiv.authorized_when_absent decides</Pill>;
  if (!op.authorized) return <Pill tone="warn">not authorized by the operator: calls are not forwarded</Pill>;
  const v = [
    op.max_diversions ? `diversion limit ${op.max_diversions}` : "",
    op.no_reply_timer ? `no-reply timer ${op.no_reply_timer}s` : "",
  ].filter(Boolean);
  return <Pill tone="ok">authorized by the operator{v.length ? ": " + v.join(", ") : ""}</Pill>;
}

function FormView({ f, change }: { f: Form; change: (e: Edit) => void }) {
  const [typing, setTyping] = useState<Partial<Record<Kind, string>>>({});
  return (
    <div className="fw-form">
      <label className="fw-row">
        <input type="checkbox" checked={f.active} onChange={(e) => change({ op: "active", on: e.target.checked })} />
        <span>
          <strong>Call forwarding on</strong>
          <span className="muted"> — off keeps the rules but forwards nothing</span>
        </span>
      </label>
      <table className="fw-rules">
        <thead>
          <tr>
            <th>On</th>
            <th>Forward</th>
            <th>To</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          {kinds.map((k) => {
            const r = f.rules[k.kind];
            const shown = typing[k.kind] ?? r?.target ?? "";
            return (
              <tr key={k.kind} className={r?.on ? "" : "off"}>
                <td>
                  <input
                    type="checkbox"
                    checked={!!r?.on}
                    aria-label={`${k.label} on`}
                    onChange={(e) => change({ op: "rule", kind: k.kind, on: e.target.checked })}
                  />
                </td>
                <td>
                  <div>
                    {k.label} <span className="muted mono">{r ? r.id : k.kind}</span>
                  </div>
                  <div className="muted fw-help">{k.help}</div>
                </td>
                <td>
                  <input
                    className="mono"
                    value={shown}
                    placeholder="+15550111"
                    aria-label={`${k.label}: forward to`}
                    onChange={(e) => setTyping({ ...typing, [k.kind]: e.target.value })}
                    onBlur={() => {
                      const v = typing[k.kind];
                      if (v === undefined) return;
                      setTyping({ ...typing, [k.kind]: undefined });
                      if (v !== (r?.target ?? "")) change({ op: "rule", kind: k.kind, target: asTarget(v) });
                    }}
                    onKeyDown={(e) => e.key === "Enter" && (e.target as HTMLInputElement).blur()}
                  />
                </td>
                <td>
                  {r && (
                    <button onClick={() => change({ op: "remove", kind: k.kind })} title="Remove the rule from the document">
                      Remove
                    </button>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <label className="fw-row">
        <span>No-reply time</span>
        <input
          type="number"
          min={5}
          max={180}
          value={f.timer}
          placeholder="default"
          onChange={(e) => change({ op: "timer", value: e.target.value })}
          aria-label="No-reply time in seconds"
        />
        <span className="muted">seconds, 5 to 180; empty: the TAS default (Settings: mmtel.cdiv.no_reply_timer)</span>
      </label>
      {f.others.length > 0 && (
        <div className="fw-others">
          Also in the document, kept as they are (edit them in the XML tab):
          <ul>
            {f.others.map((o, i) => (
              <li key={i}>
                rule <code>{o.id}</code>: {o.what}
              </li>
            ))}
          </ul>
        </div>
      )}
      <p className="muted fw-help">
        Rules are checked in document order and the first that matches is used (TS 24.604 §4.9.1.1). An unticked rule stays in the
        document with rule-deactivated, as phones do.
      </p>
    </div>
  );
}

const events: { ev: Try["event"]; label: string }[] = [
  { ev: "setup", label: "the call arrives" },
  { ev: "busy", label: "the phone answers busy (486)" },
  { ev: "no-answer", label: "nobody answers in time" },
  { ev: "not-reachable", label: "the phone cannot be reached" },
];

function TryPanel({ user, dirty, saved }: { user: string; dirty: boolean; saved: boolean }) {
  const [call, setCall] = useState<Try>({ event: "setup", media: ["audio"] });
  const t = useMutation({ mutationFn: () => api<Trial>("POST", `/api/v1/simservs/${enc(user)}/try`, call) });
  const media = (m: string, on: boolean) =>
    setCall({ ...call, media: on ? [...(call.media ?? []), m] : (call.media ?? []).filter((x) => x !== m) });
  return (
    <Panel title="Try a call" wide>
      <p className="muted fw-help">
        What the TAS would do with a call to this user, worked out by the same code as a real call, from the saved settings. No call
        is made. Incoming barring comes before forwarding and is not looked at here (Barring tab).
      </p>
      <div className="fw-try">
        <label>
          When{" "}
          <select value={call.event} onChange={(e) => setCall({ ...call, event: e.target.value as Try["event"] })}>
            {events.map((x) => (
              <option key={x.ev} value={x.ev}>
                {x.label}
              </option>
            ))}
          </select>
        </label>
        <label>
          <input type="checkbox" checked={!!call.unregistered} onChange={(e) => setCall({ ...call, unregistered: e.target.checked })} />{" "}
          user not registered
        </label>
        <label>
          <input type="checkbox" checked={!!call.anonymous} onChange={(e) => setCall({ ...call, anonymous: e.target.checked })} /> caller
          anonymous
        </label>
        <label>
          <input type="checkbox" checked={call.media?.includes("audio") ?? false} onChange={(e) => media("audio", e.target.checked)} />{" "}
          audio
        </label>
        <label>
          <input type="checkbox" checked={call.media?.includes("video") ?? false} onChange={(e) => media("video", e.target.checked)} />{" "}
          video
        </label>
        <button onClick={() => t.mutate()} disabled={t.isPending}>
          Try
        </button>
      </div>
      {dirty && <p className="muted">There are unsaved changes: the trial uses the saved settings.</p>}
      {!saved && !dirty && <p className="muted">Nothing saved yet for this user.</p>}
      {t.error && <p role="alert">{t.error.message}</p>}
      {t.data && <TrialView r={t.data} />}
    </Panel>
  );
}

const causeNames: Record<string, string> = {
  "302": "302 unconditional",
  "486": "486 busy",
  "408": "408 no reply",
  "503": "503 not reachable",
  "404": "404 not logged in",
};

function TrialView({ r }: { r: Trial }) {
  if (r.request_uri)
    return (
      <dl className="fw-result">
        <div>
          <dt>Result</dt>
          <dd>
            <Pill tone="ok">forwarded</Pill> by rule <code>{r.rule}</code>
            {r.default && <> (operator default: the user has no rule of their own for this)</>}
          </dd>
        </div>
        <div>
          <dt>Target as stored</dt>
          <dd className="mono">{r.target}</dd>
        </div>
        <div>
          <dt>Request-URI sent</dt>
          <dd className="mono">{r.request_uri}</dd>
        </div>
        <div>
          <dt>Cause (RFC 4458)</dt>
          <dd>{causeNames[r.cause ?? ""] ?? r.cause}</dd>
        </div>
      </dl>
    );
  return (
    <dl className="fw-result">
      <div>
        <dt>Result</dt>
        <dd>
          <Pill tone="idle">not forwarded</Pill> {r.note}
          {r.rule && (
            <>
              {" "}
              (rule <code>{r.rule}</code>)
            </>
          )}
        </dd>
      </div>
      {!!r.no_reply_timer && (
        <div>
          <dt>Then</dt>
          <dd>the call rings; after {r.no_reply_timer} s without an answer the no-answer rule is tried</dd>
        </div>
      )}
    </dl>
  );
}

const dirs: { dir: Dir; title: string }[] = [
  { dir: "incoming", title: "Incoming barring on" },
  { dir: "outgoing", title: "Outgoing barring on" },
];

// WaitingView is the call waiting switch. The phone acts on it (GSMA IR.92
// §2.3.4: terminal based), not the TAS.
function WaitingView({
  w,
  told,
  change,
}: {
  w: ReturnType<typeof readWaiting>;
  told: boolean | undefined;
  change: (on: boolean) => void;
}) {
  return (
    <div className="fw-form">
      <label className="fw-row">
        <input type="checkbox" checked={w.active} onChange={(e) => change(e.target.checked)} />
        <span>
          <strong>Call waiting on</strong>
          <span className="muted"> — off: the phone rejects a second call</span>
        </span>
        {!w.present && <Pill tone="idle">not set for this user: on</Pill>}
      </label>
      <p className="muted fw-help">
        The phone does call waiting itself; the TAS does not act on this setting. The phone's own switch sets it over XCAP. A change
        made here works only if the phone reads it and follows it.
      </p>
      <p className="muted fw-help">
        {told === undefined
          ? "Whether callers are told that their call is waiting: not set for this user in the HSS, so Settings mmtel.communication_waiting.notify_caller decides."
          : told
            ? "Callers are told that their call is waiting (operator option in the HSS)."
            : "Callers are not told that their call is waiting (operator option in the HSS)."}
      </p>
    </div>
  );
}

// BarringView shows the barring programmes of both directions as switches.
function BarringView({
  f,
  parts,
  change,
}: {
  f: BarringForm;
  parts: Doc["barring"] | undefined;
  change: (e: BarringEdit) => void;
}) {
  return (
    <div className="fw-form">
      {dirs.map(({ dir, title }) => {
        const d = f[dir];
        const op = parts?.[dir];
        const anyOn = Object.values(d.rules).some((r) => r.on);
        return (
          <section key={dir} className="fw-form" aria-label={title}>
            <label className="fw-row">
              <input type="checkbox" checked={d.active} onChange={(e) => change({ op: "active", dir, on: e.target.checked })} />
              <span>
                <strong>{title}</strong>
                <span className="muted"> — off keeps the rules but bars nothing</span>
              </span>
              {op?.present && !op.authorized && <Pill tone="warn">not authorized by the operator: nothing is barred</Pill>}
              {!d.active && anyOn && <Pill tone="warn">switched off: the ticked rules bar nothing</Pill>}
            </label>
            <table className="fw-rules">
              <thead>
                <tr>
                  <th>On</th>
                  <th>Bar</th>
                </tr>
              </thead>
              <tbody>
                {programmes
                  .filter((p) => p.dir === dir)
                  .map((p) => {
                    const r = d.rules[p.id];
                    return (
                      <tr key={p.id} className={r?.on ? "" : "off"}>
                        <td>
                          <input
                            type="checkbox"
                            checked={!!r?.on}
                            aria-label={`Bar: ${p.label}`}
                            onChange={(e) => change({ op: "programme", id: p.id, on: e.target.checked })}
                          />
                        </td>
                        <td>
                          <div>
                            {p.label} <span className="muted mono">{r ? r.id : p.id}</span>
                          </div>
                          <div className="muted fw-help">{p.help}</div>
                        </td>
                      </tr>
                    );
                  })}
              </tbody>
            </table>
            {d.others.length > 0 && (
              <div className="fw-others">
                Also in the document, kept as they are (edit them in the XML tab):
                <ul>
                  {d.others.map((o, i) => (
                    <li key={i}>
                      rule <code>{o.id}</code>: {o.what}
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </section>
        );
      })}
      <p className="muted fw-help">
        A call is barred when a rule matches it, unless another matching rule allows it (TS 24.611 §4.9.1.3). Outgoing barring also
        applies to the number the user forwards calls to; the caller then gets 603. The operator's voicemail address and emergency
        numbers are never barred. Outgoing calls reach the TAS only with the originating mmtel iFC in the HSS.
      </p>
    </div>
  );
}

function TryBarring({ user, dirty }: { user: string; dirty: boolean }) {
  const [call, setCall] = useState<BTry>({ direction: "incoming", party: "", media: ["audio"] });
  const t = useMutation({
    mutationFn: () => {
      const out = call.direction === "outgoing";
      const party = (call.party ?? "").trim();
      // Outgoing: as dialled, the TAS reads it. Incoming: the caller's URI.
      return api<BTrial>("POST", `/api/v1/simservs/${enc(user)}/try-barring`, { ...call, party: out ? party : asTarget(party) });
    },
  });
  const out = call.direction === "outgoing";
  const set = (c: Partial<BTry>) => {
    setCall({ ...call, ...c });
    t.reset();
  };
  const r = t.data;
  return (
    <Panel title="Try a call" wide>
      <p className="muted fw-help">
        Whether the TAS would bar a call, worked out by the same code as a real call, from the saved settings. No call is made.
      </p>
      <div className="fw-try">
        <label>
          Call{" "}
          <select value={call.direction} onChange={(e) => set({ direction: e.target.value as BTry["direction"] })}>
            <option value="incoming">to the user, from</option>
            <option value="outgoing">by the user, to</option>
          </select>
        </label>
        <input
          className="mono"
          value={call.party ?? ""}
          placeholder={out ? "as dialled: 5550111, +44…" : "+15550111"}
          aria-label={out ? "Number called" : "Caller's number"}
          onChange={(e) => set({ party: e.target.value })}
        />
        {!out && (
          <label>
            <input type="checkbox" checked={!!call.anonymous} onChange={(e) => set({ anonymous: e.target.checked })} /> caller hides the
            number
          </label>
        )}
        <button onClick={() => t.mutate()} disabled={t.isPending || (out && !call.party?.trim())}>
          Try
        </button>
      </div>
      {dirty && <p className="muted">There are unsaved changes: the trial uses the saved settings.</p>}
      {t.error && <p role="alert">{t.error.message}</p>}
      {r && (
        <dl className="fw-result">
          <div>
            <dt>Result</dt>
            <dd>
              {r.barred ? (
                <>
                  <Pill tone="warn">barred</Pill> by rule <code>{r.rule}</code>: the caller gets {r.code}
                </>
              ) : (
                <>
                  <Pill tone="ok">not barred</Pill> {r.note}
                </>
              )}
            </dd>
          </div>
          {r.request_uri && (
            <div>
              <dt>Called party</dt>
              <dd className="mono">{r.request_uri}</dd>
            </div>
          )}
        </dl>
      )}
    </Panel>
  );
}
