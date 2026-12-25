// The Logs page: the server's last records, with a filter. Shared with the voicemail
// server's pages (web/voicemail).
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import type { components } from "./api.gen";
import { getLogs, levelClass } from "./ui";

type LogLine = components["schemas"]["LogLine"];

// Each record as one line of text, for the filter.
const lineText = (l: LogLine) => `${l.level} ${l.message} ${l.fields.map((f) => `${f.key}=${f.value}`).join(" ")}`.toLowerCase();

// word and label make a button for the filter used most.
export function Logs({ word, label }: { word: string; label: string }) {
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
          placeholder={`Filter, e.g. ${word} or a Call-ID`}
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          aria-label="Filter the records"
        />
        <button onClick={() => setFilter(filter === word ? "" : word)}>{filter === word ? "All records" : label}</button>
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
