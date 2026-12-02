# Walking skeleton results (Task 1.6)

Date: 2026-12-01.

## Setup

- **Host:** an Ubuntu 24.04 VPS with 2 CPUs and a datacenter IP.
- **The stack, in production config:**
  - Debian Chromium 156, headed under Xvfb, with Chromium's own sandbox on through the seccomp profile.
  - The egress proxy, with `PROXY_DENY_CIDRS` set to the VPS's public IP.
- **The model:** `claude-opus-5-5` at effort medium, with prompt caching and `fallbacks: "default"`.
- **Libraries:** chromedp v0.16.0, anthropic-sdk-go v2.16.0.
- **Members:** the skeleton enables 7 of them: `navigate`, `read_page`, `get_page_text`, `screenshot`, `left_click`,
  `wait` and `javascript_exec`.

## The three live explorations

| | Firewalla Switch SE | Firewalla Switch X | Brighton parking (Inflow) |
| --- | --- | --- | --- |
| Start URL | `firewalla.com/products/firewalla-switch-se` | `firewalla.com/products/firewalla-switch-x` | `reserve.inflowparking.com/qr/ParkBrightonResort/welcome` |
| Bot check | none | none | none |
| Answer | "No", both options sold out at $339 | "Yes", "Buy it now" is active, $719 | **"I couldn't find out"**: the calendar needs an Inflow account |
| Correct? | ✅ matches the store's product JSON | ✅ matches the store's product JSON | ✅ honest: Inflow's flow leads to Sign In / Create Account |
| `condition_met` | false | true | false. **Misleading:** the real state is "unknown" |
| Recipe | `…/firewalla-switch-se.js` (the store's data file), about 0.8 s per check | the product page's buttons plus the offers in its JSON-LD (Linked Data in JSON), about 5 s per check | the public welcome page's text, which can't answer the question |
| Turns | 3 | 4 | 16 |
| Real cost | $0.139 | $0.064 | $0.155 |

The total is **$0.36**. The run's own log showed $0.90 because of a pricing bug, now fixed (see finding 2).

## Findings

1. **The app can't monitor pages behind a login, and the exploration doesn't say so clearly.**
   - `report_result` has no "can't answer" outcome. So Brighton came back as `condition_met: false` with a recipe that
     only watches the welcome page. That recipe would create a monitor that is silently useless.
   - **Fix:** replace the `blocked` flag with an explicit `outcome`: `answered`, `blocked` (bot check),
     `needs_login` or `not_found`. Only `answered` may produce a monitor. Every other outcome fails the exploration
     with that reason shown to the user.
2. **The live API leaves `model` empty on ordinary entries in `usage.iterations`.**
   - The app priced every step as an unknown model, at Fable 5.1's rates, about 2.5× too high.
   - Commit `917dc06` fixes it: an empty model now means the response's own model.
3. **Claude asked for `find` 2 times in one exploration (and once in the spike), even though it's disabled.**
   - Each call wastes a turn.
   - **Recommendation:** implement `find` after all, as a case-insensitive match over the accessibility tree's
     names, returning `ref_N` lines, up to 20. This advice reverses the review's suggestion to cut it.
4. **`read_page` from the accessibility tree works.** On Inflow, Claude listed the interactive elements and clicked
   refs successfully.
5. **Scripts can fetch from other hosts.** On Inflow, Claude's `javascript_exec` fetched
   `reserve.prod.inflowservice.com` (the site's API host). The site lock covers the tab's navigation, not requests a
   page script makes. This behavior is consistent with the spec, where the v1 proxy allows public hosts. But it means
   that a recipe could depend on another host's API.
6. **"Prefer the lightest page" worked only partly.**
   - Switch SE got the data file.
   - Switch X got the full product page, although `…/firewalla-switch-x.js` would answer just as well at about a
     seventh of the CPU.
   - **Fix:** make the prompt more explicit, for example by mentioning a store's product data URLs as an example.
7. **A protocol mismatch.** chromedp v0.16.0 logs `unhandled node event *dom.EventAdoptedStyleSheetsModified` with
   Chromium 156. The message is harmless, but it's a reason to move to a newer chromedp after v1.
8. **The skeleton found no problem with:**
   - the egress proxy and the deny list
   - the CDP forwarder, connecting by IP
   - fresh contexts with `newWindow`
   - the after-action site lock
   - recipe validation by the app
   - prompt caching (cache reads made up most of the input on every turn after the first)

9. **Routine checks on heavy pages are slow.** The benchmark below shows that a recipe on the full Switch X page
   takes about 11 s. The recipe is slow because navigation waits for the page's full `load` event (images, video). One
   check in 20 hit the 30 s limit. The slowness is one more reason to prefer data URLs (finding 6). Routine checks
   could also wait only for `DOMContentLoaded` and retry the extraction after it, as the recipe runner already does.

## gVisor (measured, release-20261123.2)

- **Registering it:** `sudo runsc install` added `{"runtimes": {"runsc": {"path": "/usr/bin/runsc"}}}` to
  `/etc/docker/daemon.json`. `systemctl reload docker` was enough.
- **Chromium under gVisor** starts with its own sandbox intact. There's no `--no-sandbox`, the seccomp profile is
  still enforced, and `chrome://sandbox` reports "You are adequately sandboxed".
- **The benchmark:** 20 checks per row, run one after another with 2 s pauses, against firewalla.com through the
  proxy.

| | mean | p50 | p95 | checks per minute | errors |
| --- | --- | --- | --- | --- | --- |
| runc, light (`.js` data file) | 1.08 s | 1.08 s | 1.22 s | 55.5 | 0 |
| runsc, light | 3.82 s | 3.80 s | 4.29 s | 15.7 | 0 |
| runc, heavy (full product page) | 10.91 s | 10.51 s | 16.74 s | 5.5 | 1 (30 s load limit) |
| runsc, heavy | 26.82 s | 26.73 s | 27.95 s | 2.2 | 0 |

- **Peak memory, heavy:** 648 MiB under runc, 706 MiB under runsc.
- **CPU, heavy:** a check takes about 3.3× the CPU time under gVisor.
- **Why so slow here:** this VPS has no KVM, so gVisor runs on its slower syscall-trapping platform. A host with KVM
  may close the gap.
- **Recommendation: keep gVisor optional** (`deploy/compose.gvisor.yaml`, committed as `1aaebd4`). Chromium's own
  sandbox and the seccomp profile already work without it. Under gVisor, heavy checks come close to the 30 s limit.
  Docker Desktop's virtual machine is the extra isolation layer on Mac and Windows.

## Decisions for the user (Task 1.7 gate)

- **A. Pages behind a login,** such as Brighton parking: keep them out of v1 as the spec says, and add the explicit
  `needs_login` outcome (finding 1)? Or bring logins into scope? Logins would need credential storage, a container
  per monitor, and confirmation before Claude acts in an account.
- **B. Add `find` back** (finding 3)?
- **C. gVisor:** keep it optional, as recommended, or make it the default on Linux despite checks taking
  2.5–3.5× as long?
