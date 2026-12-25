# ORIGIN — web

Partly copied. The frame of the UI comes from vectorcore-IMS; the pages are written here.

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `web`
- Source commit: de6530b (2026-12-11)
- Copied: 2026-12-11

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Copied files

- `embed.go`, `tsconfig.json`, `vite.config.ts`, `index.html` — whole.
- `package.json`, `package-lock.json` — the same packages and versions.
- `src/ui.tsx`, `src/settings.tsx`, `src/style.css` — whole.

## Written here

- `src/main.tsx` — the TAS's pages: overview, call forwarding, settings, logs (the logs page
  and the router modelled on the source's `main.tsx`).
- `src/cdiv.tsx`, `src/simservs.ts` — the call forwarding page.
- `src/conferences.tsx`, `src/conference.ts` — the conferences page; `src/api.ts` — API requests.
- `src/logs.tsx` — the logs page, shared with the voicemail server's pages.
- `voicemail/` — the voicemail server's pages, a UI of its own with its own build (`voicemail/dist`), embedded only in that
  program. It uses `src/ui.tsx`, `src/settings.tsx`, `src/logs.tsx`, `src/api.ts`, `src/conference.ts` and `src/style.css`.
- `test/simservs.test.ts` — tests of `src/simservs.ts` (`npm test`).

## Local changes

- `index.html`: title "VectorCore TAS".
- `vite.config.ts`: the dev server proxies `/api` to 127.0.0.1:8085 (the TAS's API port).
- `package.json`: name `vectorcore-tas-ui`; scripts for the two UIs (TAS, voicemail); a `test`
  script; dev dependency `jsdom` (the browser's DOMParser and XMLSerializer for the tests
  under Node).
- `src/ui.tsx`: `Neighbours`, `Neighbour` and `diameterTone` removed (the TAS has no
  Diameter peers).
- `src/style.css`: rules for the logs filter and the call forwarding page appended.
