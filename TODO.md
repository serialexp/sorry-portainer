# Follow-up

- Found in the jp1 Podman switch (2026-11-08):
  - **For Bart:** two jp1 health checks were already unhealthy under Docker. groovewhale `web` checks `localhost`, which busybox wget resolves to `::1`, while nginx listens on IPv4 only. homes `mysql` pings the default socket, while mysql 8.4 puts it at `/var/lib/mysql/mysql.sock`; it also logs that `errmsg.sys` is missing. Details in caddy-podman.md.
  - podman-compose 1.0.6 makes a compose file's only declared network the default. Services without `networks:` then join that network (often the external `caddy`) instead of `<project>_default`, as Docker would put them, and a service naming `default` fails with "missing networks: default". The agent could warn on save, or add `default` when a file declares only external networks.

- Found while adding container health (2026-11-09):
  - `biome check src` fails across most frontend files (organizeImports, useSelfClosingElements, useButtonType, a11y role rules); only `biome format` is clean. Either fix the lint findings or configure the rules the project doesn't want, then make `biome check` the gate.

- Found during relay hardening (2026-09-24), narrowed 2026-11-05 (listener timeouts and SIGTERM handling now exist):
  - Server shutdown gives in-flight web requests 10 seconds; a stack operation that runs longer is cut off when the process exits and the agent sessions close with it.

- Verify `podman-compose` successful exit implies the intended workload was created and started; the installed provider has previously printed pull errors while returning exit code 0. Do not equate operation success with running containers until this check exists.

- Found while making agents survive restarts and reboots (2026-09-25):
  - **Needs Bart's decision:** after a reboot, bringing a stack back also starts one-off services that had exited on purpose (Docker only restarts containers with a restart policy). Options in `docs/design/stack-secrets.md`.
  - `podman-compose up -d` on existing containers prints a "name already in use" error for each before it falls back to `podman start`; the stack output shown in the UI looks alarming although it worked.
  - "starts after reboot" is the desired state, not the live one; the stack list shows the live container state separately.

- Found while building stack secrets (2026-09-24):
  - podman-compose 1.0.6 `down` leaves `<project>_default` networks behind. Older test runs left several `sorry-podman-test-*` and `sorry-local-a-podman-smoke-*` networks on Bart's machine (not removed; not mine). The secrets live test removes its own.
  - Verify the hook with crun, and on Ubuntu 26.04 / Podman 5.x under the dedicated agent user.
  - UI: the sidebar container count and host page don't refresh after a stack start; "Save and start" on the edit page saves a new revision even when nothing changed; the secrets panel's delivery line doesn't refresh after an unlock push.
  - Stack deletion doesn't exist yet; when added it must delete the stack's secrets on the master and make the agent forget them.
  - Backups of the master's sealed secret store (`<state_dir>/secrets`) are undecided.

- Found while deploying to jp1 and hel1 (2026-11-05):
  - jp1's disk: unused Docker images pruned with Bart's approval (18.8 GB; 94% → 68% used). Still open: the uncapped journal (4 GB), no Docker log rotation, the orphaned `captain--onedev` volume (1 GB). `homes_mysql-data` (19 GB, cached pages) Bart clears himself. jp1 also runs a host MySQL (Ubuntu's mysql-server 8.0 on 127.0.0.1:3306/33060, one database `spacetraders`); Bart (2026-11-06): spacetraders doesn't run on jp1, so it is unused. Agent-user containers can reach it once loopback is mapped; remove it once Bart confirms (with or without a dump of `spacetraders`). Docker images keep accumulating until jp1 moves to Podman.
  - Image pruning in the agent: Podman only. First piece, agreed in principle: `images.prune` on command (`podman image prune -a`) with confirmation in the Images tab, a deadline and bounded output, reporting the space freed. Possible later: scheduled prune (`--filter until=`), disk-usage warning in host info.
  - Agent `setup` on Ubuntu 24.04 with Docker present installs an incomplete Podman: apt takes Docker's `runc` for `crun | runc`, and netavark isn't pulled in (CNI fallback). Install `crun netavark aardvark-dns passt` explicitly. Details in `docs/design/caddy-podman.md`.
  - Moving jp1 from Docker to Podman (Bart hopes within days; Caddy part designed in `docs/design/caddy-podman.md`): Caddy (caddy-docker-proxy reads Docker labels; rootless ports 80/443 need `ip_unprivileged_port_start`), the dashboard's listen address and label container in the role, copying 24.8 GB of volumes, Portainer stacks becoming sorry-portainer stacks (podman-compose differences), and `jp1-` container name prefixes.
  - Not yet tested: a reboot of jp1. The dashboard listens on the Caddy network's gateway address, which exists only once Docker is up. The unit is ordered `After=docker.service` and restarts every 5 s if the bind fails, so it should recover either way. Check the journal after the next reboot.
  - Every release means copying asset URLs and checksums into `deploy/rsansible/vars/release.yml` by hand, because Gothab has no by-tag download URL. Either Gothab gets one, or a small script fills the file from `gt release view`.
  - The role doesn't remove hosts or the label container; removing a host is `hosts remove` by hand.

- From the Codex/Antigravity review (2026-11-05), deferred by Bart until after v0.2.0:
  - The control listener's failure log (`internal/server/control.go`) is keyed by the full remote address, so rotating IPv6 addresses evict real entries and escape the per-address limit. Key it by `clientPrefix` (/64) and add a global lines-per-minute budget.
  - `enroll --replace` and a running agent's renewer both write the staged key and bundle. `enroll` should take the agent directory lock and refuse while the agent holds it.
  - Any 503 sets the enrollment page to "unavailable", which hides Refresh, so a transient 503 leaves no retry.
  - Reported but not verified: repeated immediate renewals once the CA has under 30 days left; a 128-character host ID gets a 129-character default prefix.
  - Deployment note: the default web listen address `:8080` binds every interface.
- [ ] Agent: `stacks.inspect` for a missing stack answers `open /var/lib/sorry-portainer-agent/stacks/NAME/compose.yaml: no such file or directory`. Answer "stack NAME does not exist" instead, without the agent's paths (seen through the CLI, 2026-11-07; the dashboard shows the same).
- [ ] UI, Stack detail body: the design's Stack page (`StackDetail.dc.html`) has tabs (Overview, Compose, …), a "Last operation" card, an "After a reboot" card, and Services/Secrets/Volumes cards; ours still has the older services table, Secrets and Revisions blocks. Only the header was moved to the design (2026-11-10). Ask Bart before redoing the body.
- [ ] UI, Image detail: the design's header has "Pull again"; there is no image pull in the agent or API yet, so the button is left out.
- [ ] UI: a full page load of `/local-a/volumes` briefly shows "No volumes on local-a" (and zero counts) before the host's resources arrive. Show a loading state until the first load finishes.
- [ ] Images page (found 2026-11-10): on Podman 4.9 every image shows as "untagged image". `podman images --format json` leaves `RepoTags` null and lists the tags under `Names`; `podman.Client.Images` reads only `RepoTags`. Check what Podman 6.1 (jp1) returns, then read `Names` too.
- [ ] Stack editor (found 2026-11-10): after a successful "Save and start" the page stays with the output, says "Changes saved. You can retry Start without saving another version." and offers "Retry start", which reads as a failure. Ask Bart what a successful start should do (go to the stack page?).
- [ ] Image updates: an update leaves the image the service ran before on the host, unused. Image pruning (above) would reclaim it.
- [ ] Real-Podman integration tests (found 2026-11-16): each run left its Compose network (`sorry-podman-*_default`) behind, because podman-compose 1.0.6's `down` does not remove networks. Fixed 2026-11-17: every live test's cleanup removes its network if `down` left it (`removeProjectNetwork`). Still open: the 23 networks earlier runs left on the workstation (not removed), and `Manager.Down` on hosts still on 1.0.6 (1.5.0's `down` removes the network itself; agent hosts now get 1.5.0).
- [ ] podman-compose 1.5.0 waited without limit for `depends_on: condition: service_healthy` (found 2026-11-17). Fixed by podman-ubuntu's patch (commit 211081c, revision 4: `up` fails with "container X is unhealthy / has no healthcheck"); not yet released, pinned or deployed. Still open: an update still tears the old containers down before that failure, so a stack whose dependency can't become healthy ends with the dependents not started; consider the stack page warning before an update when a `service_healthy` dependency is unhealthy.
- [ ] `TestRealPodmanStackSecrets` with podman-compose 1.5.0 on the workstation's Podman 4.9.3 failed once in 5 runs (2026-11-17) at `podman exec … touch /tmp/fail`: "exec died event … not found: unable to find event", a Podman events lookup, not compose. Passed 3 of 3 on rerun.

- Found while building registry logins (2026-11-12): after an unlock, `Server.pushAllHosts` (`internal/server/secrets.go`) starts one goroutine per connected host for the stack-secret push and `testUntested`, with no bound. The registry login round before it is 8-wide; the secret push should use the same bounded fan-out.
- Found while encoding registry logins once (2026-11-12): the agent still encodes each response twice (`json.Marshal` of the result, then `protocol.Encode` copies it into the envelope; `internal/relay/agent.go`). Large answers (container lists, stack output, logs) would halve their allocations by writing a `protocol.Frame` as the server session now does.
