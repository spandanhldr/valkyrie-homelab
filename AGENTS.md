# Working on Valkyrie

Rules for anyone changing this repository, people and AI coding assistants alike. Valkyrie
runs as root on a real home server, holds the owner's passwords and controls their disks,
containers and VMs: treat every change as production code with a security review.

## 1. Product principles

- **No-code for the owner.** Assume the owner can only use the web dashboard. Every setting
  and everyday task must be possible there; a terminal step is acceptable only for installing,
  updating, and recovery when the dashboard itself cannot run. Never add a feature that needs a
  config file to be edited by hand.
- **Detect, don't hard-code.** No hard-coded lists of ports, device names, addresses, paths or
  versions where the system can be asked (the kernel, Docker, libvirt, the guest agent, the
  answer of a service). Fixed values are allowed only for Valkyrie's own components (its own
  ports, users, paths) and must be named constants with a comment saying why.
- **Plain words.** Labels, messages and confirmations say what will actually happen, in the
  user's terms. A confirmation lists the real effects (which apps stop, which messages are
  sent); a failure says what went wrong and what to do next. Use one name for one thing across
  the UI and the docs.
- **Fail safe.** When something is unknown, broken or missing, refuse, keep the last good
  state and say so — never guess, never continue half-done.

## 2. Security model (must not be weakened)

Four layers, each with only the rights it needs:

| Layer | Runs as | May | Must never |
| --- | --- | --- | --- |
| nginx + session gateway (`backend/gateway`) | unprivileged | own browser sessions, check `Origin`, forward `/__valkyrie/api/v1/…` with a header allowlist, set CSP and security headers | forward `/internal/…`, accept sessions without the per-tab proof, fail open when the API is down |
| Django homepage (`homepage/`) | `valhome` | serve HTML and static files on 127.0.0.1 | call the agent, hold secrets, run anything privileged |
| Backend API (`backend/valkyrie_api`) | `valapi`, Unix socket 0600, no TCP | validate requests, call the agent's fixed routes, keep dashboard state | run as root, join the `docker` group, touch the host directly, store passwords or session tokens |
| System agent (`system-agent/`) | root, Unix socket 0660 root:valapi, `SO_PEERCRED` checked | the explicitly listed operations, each validated | expose TCP, offer a shell, generic Docker/HTTP/file forwarding, or anything the API can steer into arbitrary root actions |

- **A homepage release never executes root infrastructure.** Releases are packed by the
  installer from the owner's source copy, health-checked by the agent and rolled back on
  failure. Valkyrie's own code is never downloaded or replaced automatically. The only
  automatic internet use is Alpine's package and security database (for Updates, on the
  owner's schedule) and app logo images from the fixed icon library (size-limited, type-checked,
  cached, shown only as `<img>`). Adding any other automatic download needs a strong reason
  and a mention in the docs.
- **Every agent route is an allowlisted operation.** Fixed paths, JSON bodies with unknown
  fields refused (`DisallowUnknownFields`), body size limits, timeouts, no query strings unless
  registered. New routes go through the same peer check and role registration.
- **Dangerous actions carry the password** and the agent checks it with PAM (rate-limited):
  power, installs, deletions, disk operations, root file mode, running commands, Watchdog saves
  and runs. Never cache it on the server; the browser keeps it only for the open editor.
- **Input validation happens in the agent**, even when the API or the page also checks. Names,
  IDs, hosts, URLs, ports, paths and sizes have explicit formats and limits; reject control
  characters and newlines in anything that becomes a header, file, argument or log line.
- **No shell interpolation of user values.** Run programs with an argument list
  (`exec.Command(name, args...)`), never `sh -c` with user text. The one deliberate exception,
  Watchdog's *Run a command*, runs as the administrator account (never root), with values passed
  as environment variables, never pasted into the command.
- **Files:** resolve every path inside `/` with `openat2` (`RESOLVE_IN_ROOT`, no magic links);
  normal file access runs as the admin user; root mode exists only while unlocked with the
  password, refuses top-level folders and `/proc`, `/sys`, `/dev`, and logs every change.
- **Disks and the boot USB:** the boot disk is always protected. Destructive operations need the
  password, an explicit target, a check that nothing is mounted or in use, and a confirmation
  that names the target and what will be lost (a step-by-step plan for multi-step work such as
  moving to a new disk). Never document a command that erases a real disk without a separate,
  clearly scoped procedure that names how to identify the target.
- **Secrets** (passwords, tokens, webhook URLs, API keys, SMTP and SMB credentials) are stored
  only on the server, readable by the owning service only, and **never returned by the API**:
  return `has_secret` (and at most a host name) instead. A blank field on edit keeps the saved
  value only for the same kind of credential. Never log secrets or put them in URLs, error
  messages, notifications, test fixtures or the repository.
- **Outbound requests** go only to addresses the owner entered or that come from Valkyrie's own
  inventory (for example its VMs) — never to an address taken from a request, a page or a
  third-party answer. Probes are read-only, time-limited and size-limited, use no proxy, follow
  at most 5 redirects, and never carry credentials or the owner's headers to another host or
  from HTTPS to HTTP (`redirectPolicy` in the Watchdog).
- **Browser side:** keep the CSP (`frame-ancestors 'none'`, `object-src 'none'`, `base-uri
  'none'`), `nosniff` and `Referrer-Policy`. Build DOM with `textContent`/`createElement`; use
  `innerHTML` only with constant markup written in the code (icons), never with a value from the
  server or the user — the homepage tests check this for the VM page. Never load scripts, fonts or
  styles from a CDN at runtime; vendored libraries live in `homepage/static/` with their
  licence. Downloads use single-use, short-lived tickets; previews never render SVG or HTML.
- **Dependencies:** the agent uses the Go standard library only; the server gets Python
  packages from Alpine (`apk`), never pip. Adding a dependency needs a reason and must be
  available as an Alpine package.
- **Containers and VMs** created by Valkyrie get no extra privileges unless the owner asks in
  the dashboard, which then says plainly what the option allows.
- **State that must survive a reboot** is written by the agent to an allowlisted set of files on
  the boot USB (atomic write, size limit, type check). Never commit runtime data, backups or
  the owner's state.

## 3. Changing code

- Read the code that is there before changing it, and keep the change's scope to what was asked.
  Remove code that the change makes unused; don't leave dead files, placeholders or duplicates.
- Backward compatibility: an update must keep working on a server that has older saved data
  (monitors, settings, app edits). Convert old formats on load, carry old settings over once,
  and never delete the owner's data as part of an update.
- Keep the agent's tests hermetic (temporary folders and fakes, no real PAM, Docker, QEMU or
  network): the installer runs them on the server. Format Go with `gofmt`.

## 4. Testing (required for every change)

- Test the failure and refusal paths, not only the happy path: wrong password, invalid and
  oversized input, missing permissions, a service that is down or slow, timeouts, a cut-off
  download, a reboot in the middle, an old saved format.
- Run the relevant suites before pushing: `go test -race ./...` and `go vet ./...` in
  `system-agent/`; the backend and gateway tests; the homepage tests, and the Chromium browser
  tests for UI changes (`VALKYRIE_TEST_BROWSER=1`), at desktop and tablet/touch sizes.
- For UI work, also look at the result (screenshots), on wide and narrow screens.
- Wait for CI (including the diskless Alpine install-and-reboot run) after pushing. A CI
  failure caused by something outside the code (a registry limit, a network drop) is fixed in
  CI or re-run — never ignored, and never "fixed" by weakening a check.
- Say exactly what was tested for real, what was simulated, and what still needs checking on
  the owner's hardware (a live reboot, real disks, Windows, external services).

## 5. Documentation

- **All documentation lives in `docs/`**, one numbered guide per topic, listed in
  `docs/README.md`. Code folders contain no README or guide files (vendored libraries keep only
  their licence and a short `SOURCE.txt` saying where they came from). The root `README.md` is
  the project's front page: what Valkyrie is, the install steps and links into `docs/` —
  keep it short and visual, and put details in the guides.
- Update the relevant guide in the same change whenever behaviour, installation, settings,
  security, ports, storage, startup, troubleshooting or recovery change. Write for
  beginners.
- For every procedure say where it runs (the dashboard, the server over SSH, or another
  computer), what is needed first, the exact copyable commands, what the result should look
  like, and what survives a reboot. Mark examples and machine-specific values as such.
- Explain each thing in one guide and link to it from the others instead of keeping a second
  copy. Keep `docs/README.md`, each guide's navigation line and every link and anchor working.
- **Neutral examples only.** In docs, screenshots, tests, fixtures, commit messages and example
  data, the account is always `admin`, the server `valkyrie` / `valkyrie.local`, addresses
  `192.168.1.x` and names generic (`win-server`, `you@example.com`). Never the owner's real user
  name, host names, addresses, e-mail, files or apps.
- **Screenshots stay current.** The pictures in `docs/images/` are made with
  `.github/screenshots/take_screenshots.py` against a test server running the latest code; it
  replays example data, always shows the account as `admin` and refuses a picture in which the
  real login name is visible. Whenever a change alters a pictured page (overview, VMs, Watchdog
  list, workflow editor, Run workflow), regenerate them in the same change and look at them.
  The film on the front page shows the same pages: render it again (`docs/15-testing.md`) when
  one of them looks clearly different. `docs/images/banner.svg` is made by
  `.github/video/banner.py`; never edit it by hand.
