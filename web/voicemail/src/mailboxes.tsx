// The Mailboxes page: every mailbox, and one with its messages.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { api } from "../../src/api";
import { who } from "../../src/conference";
import { PageHead, Panel, Pill, fmt } from "../../src/ui";
import type { components } from "./api.gen";
import { caller, identity, length, matching, reasonText, title, type Mailbox, type Message } from "./mailbox";

type Detail = components["schemas"]["MailboxDetail"];

const path = "/api/v1/mailboxes";
const boxPath = (id: string) => `${path}/${encodeURIComponent(id)}`;
const shown = 100;

export function Mailboxes() {
  const { data, error } = useQuery({ queryKey: ["mailboxes"], queryFn: () => api<Mailbox[]>("GET", path), refetchInterval: 5000 });
  const [filter, setFilter] = useState("");
  const found = matching(data ?? [], filter);
  return (
    <>
      <PageHead title="Mailboxes" sub={data && `${fmt(data.length)} mailbox${data.length === 1 ? "" : "es"}`} />
      {error && <p role="alert">Cannot read the mailboxes: {error.message}</p>}
      <Panel title="Add a mailbox" wide>
        <Make />
      </Panel>
      {data && data.length === 0 && <p>No mailbox yet.</p>}
      {data && data.length > 0 && (
        <Panel
          title="All mailboxes"
          wide
          aside={<input type="search" placeholder="Number or address" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Find a mailbox" />}
        >
          {found.length === 0 ? (
            <p>No mailbox matches.</p>
          ) : (
            <div className="conf-table">
              <table>
                <thead>
                  <tr>
                    <th>User</th>
                    <th>New</th>
                    <th>Old</th>
                    <th>Greeting</th>
                    <th>PIN</th>
                    <th>Since</th>
                  </tr>
                </thead>
                <tbody>
                  {found.slice(0, shown).map((b) => (
                    <tr key={b.id}>
                      <td>
                        <Link to={`/mailboxes/${encodeURIComponent(b.id)}`}>{title(b)}</Link>
                      </td>
                      <td>{b.new_messages > 0 ? <Pill tone="ok">{b.new_messages}</Pill> : 0}</td>
                      <td>{b.old_messages}</td>
                      <td>{b.own_greeting ? "own" : "standard"}</td>
                      <td>{b.pin_set ? "set" : "none"}</td>
                      <td>{new Date(b.created).toLocaleDateString()}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {found.length > shown && (
            <p className="muted">
              The first {shown} of {fmt(found.length)}. Type more of the number to find the others.
            </p>
          )}
        </Panel>
      )}
    </>
  );
}

function Make() {
  const [v, setV] = useState("");
  const go = useNavigate();
  const client = useQueryClient();
  const make = useMutation({
    mutationFn: (id: string) => api<Mailbox>("POST", path, { identity: id }),
    onSuccess: (b) => {
      client.invalidateQueries({ queryKey: ["mailboxes"] });
      go(`/mailboxes/${encodeURIComponent(b.id)}`);
    },
  });
  const uri = identity(v);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (uri) make.mutate(uri);
  };
  return (
    <form onSubmit={submit}>
      <div className="fw-row">
        <input className="vm-user" value={v} onChange={(e) => setV(e.target.value)} placeholder="+15550100 or a SIP address" aria-label="The user's number or address" />
        <button disabled={!uri || make.isPending}>Add</button>
        {v.trim() !== "" && !uri && <span className="muted">Type the number with + and country code, or a full SIP address.</span>}
      </div>
      <p className="muted fw-help">
        With <code>voicemail.mailboxes: everybody</code> this is not needed: a mailbox is made when it is first used. If the user has one,
        it is opened.
      </p>
      {make.error && <p role="alert">Not added: {make.error.message}</p>}
    </form>
  );
}

export function OneMailbox({ listening }: { listening: boolean }) {
  const { id = "" } = useParams();
  const go = useNavigate();
  const client = useQueryClient();
  const key = ["mailbox", id];
  const { data: b, error } = useQuery({
    queryKey: key,
    queryFn: () => api<Detail>("GET", boxPath(id)),
    refetchInterval: 5000,
    retry: (n, e) => (e as Error & { status?: number }).status !== 404 && n < 3,
  });
  // Deletes a part of the mailbox (sub), or all of it ("").
  const remove = useMutation({
    mutationFn: (sub: string) => api<void>("DELETE", boxPath(id) + sub),
    onSettled: (_, failed, sub) => {
      client.invalidateQueries({ queryKey: ["mailboxes"] });
      if (sub === "" && !failed) go("/mailboxes");
      else client.invalidateQueries({ queryKey: key });
    },
  });
  const ask = (text: string, sub: string) => confirm(text) && remove.mutate(sub);
  const back = <Link to="/mailboxes">All mailboxes</Link>;
  if (error)
    return (
      <>
        <PageHead title="Mailbox" sub={back} />
        <p role="alert">Cannot read the mailbox: {error.message}</p>
      </>
    );
  if (!b) return null;
  const count = b.messages.length;
  return (
    <>
      <PageHead title={`Mailbox of ${title(b)}`} sub={back} />
      {remove.error && <p role="alert">Not done: {remove.error.message}</p>}
      <Panel title="Messages" wide aside={<span className="muted">{b.new_messages} new · {b.old_messages} old</span>}>
        {count === 0 ? (
          <p className="muted">No messages.</p>
        ) : (
          <div className="conf-table">
            <table>
              <thead>
                <tr>
                  <th>Received</th>
                  <th>From</th>
                  <th>Called</th>
                  <th>Reason</th>
                  <th>Length</th>
                  <th></th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                {[...b.messages].reverse().map((m) => (
                  <Row
                    key={m.id}
                    m={m}
                    src={listening ? `${boxPath(id)}/messages/${encodeURIComponent(m.id)}/audio` : undefined}
                    busy={remove.isPending}
                    drop={() => ask(`Delete this message (${length(m.seconds)}, received ${new Date(m.received).toLocaleString()})? It cannot be brought back.`, `/messages/${encodeURIComponent(m.id)}`)}
                  />
                ))}
              </tbody>
            </table>
          </div>
        )}
        {!listening && count > 0 && (
          <p className="muted fw-help">
            Messages cannot be played here: <code>api_listening</code> is off.
          </p>
        )}
      </Panel>
      <Panel title="User" wide>
        <dl>
          <div>
            <dt>Numbers and addresses</dt>
            <dd className="mono">
              {b.identities.map((i) => (
                <div key={i}>{i}</div>
              ))}
            </dd>
          </div>
          <div>
            <dt>Mailbox since</dt>
            <dd>{new Date(b.created).toLocaleString()}</dd>
          </div>
          <div>
            <dt>Greeting</dt>
            <dd>{b.own_greeting ? "the user's own" : "standard"}</dd>
          </div>
          <div>
            <dt>PIN</dt>
            <dd>{b.pin_set ? "set" : "none"}</dd>
          </div>
          <div>
            <dt>Visual voicemail</dt>
            <dd>
              {b.visual ? (
                <>
                  {b.visual.active ? "on" : "off"} since {new Date(b.visual.since).toLocaleString()}
                  <div className="muted">
                    +{b.visual.number}
                    {b.visual.client && ` · ${b.visual.client}`}
                  </div>
                </>
              ) : (
                "not used"
              )}
            </dd>
          </div>
        </dl>
        <div className="fw-actions">
          <button
            disabled={!b.pin_set || remove.isPending}
            onClick={() => ask("Remove the PIN? The user can set a new one from their own phone.", "/pin")}
          >
            Remove PIN
          </button>
          <button
            disabled={!b.own_greeting || remove.isPending}
            onClick={() => ask("Delete the user's own greeting? Callers then hear the standard one.", "/greeting")}
          >
            Back to standard greeting
          </button>
          <button
            disabled={!b.visual?.active || remove.isPending}
            onClick={() => ask("Turn off visual voicemail for this user? Their phone can turn it on again.", "/visual")}
          >
            Turn off visual voicemail
          </button>
          <button
            className="danger"
            disabled={remove.isPending}
            onClick={() =>
              ask(`Delete the mailbox of ${title(b)} with ${count === 1 ? "its message" : `its ${count} messages`}, greeting and PIN? It cannot be brought back.`, "")
            }
          >
            Delete mailbox
          </button>
        </div>
      </Panel>
    </>
  );
}

function Row({ m, src, busy, drop }: { m: Message; src?: string; busy: boolean; drop: () => void }) {
  // The audio is fetched only when asked for.
  const [open, setOpen] = useState(false);
  return (
    <>
      <tr>
        <td>{new Date(m.received).toLocaleString()}</td>
        <td title={m.from}>{caller(m)}</td>
        <td title={m.to}>{who(m.to)}</td>
        <td>{reasonText(m.reason)}</td>
        <td>{length(m.seconds)}</td>
        <td>{m.new ? <Pill tone="ok">new</Pill> : <Pill tone="idle">heard</Pill>}</td>
        <td>
          <div className="vm-buttons">
            {src && <button onClick={() => setOpen(!open)}>{open ? "Close" : "Play"}</button>}
            <button className="danger" disabled={busy} onClick={drop}>
              Delete
            </button>
          </div>
        </td>
      </tr>
      {src && open && (
        <tr>
          <td colSpan={7}>
            <audio className="vm-audio" controls autoPlay src={src} />
          </td>
        </tr>
      )}
    </>
  );
}
