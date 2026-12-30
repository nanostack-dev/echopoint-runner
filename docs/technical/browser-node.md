# Browser node

A `browser` node (`spi.KindBrowser`, [`pkg/node/browser_node.go`](../../pkg/node/browser_node.go)) runs steps in Chromium: open a page, fill a form, click, check what a person sees, read a value for the next node. It runs on a self-hosted runner whose operator opted in, and in an [Echopoint Cloud job](#in-a-cloud-job) whose host gives it a browser for public addresses.

[saltimbanque](https://github.com/nanostack-dev/saltimbanque) drives the browser and owns the step format: how a target is found, how long a step waits, what each verb accepts ([steps](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md)). This page covers what the runner adds.

## Turn it on

| Variable | Default | Meaning |
| --- | --- | --- |
| `ECHOPOINT_BROWSER_ENABLED` | `false` | Runs browser nodes and declares the capabilities `browser_node`, `browser_page_settings`, `browser_video`, `browser_page_errors` and `browser_session` on every claim. |
| `ECHOPOINT_BROWSER_PATH` | empty | The Chromium to start. Empty takes `SALTIMBANQUE_CHROMIUM`, then the build that `saltimbanque install` downloaded, then an installed Chromium or Chrome. |
| `ECHOPOINT_BROWSER_MAX_CONCURRENT` | `2` | Browsers at once. More browser nodes wait for a free place. |
| `ECHOPOINT_BROWSER_NETWORK` | `private` | `private`: pages may open private and loopback addresses, as request nodes do. `public`: only the public internet. |
| `ECHOPOINT_BROWSER_SANDBOX` | `false` | Chromium's own sandbox. Docker's default seccomp profile refuses it. |
| `SALTIMBANQUE_FFMPEG` | empty | The ffmpeg that converts a [video](#video). Empty takes the one in `PATH`. |

[`Dockerfile.browser`](../../Dockerfile.browser) is the runner with the Chromium build that this version of saltimbanque was tested with, pushed as `main-<sha>-browser` beside the plain image. It enables browser nodes itself, and has a small ffmpeg for videos.

The image has the libraries, fonts and commands that a run needs and little else, because its size is most of the time of a first start:

- **No graphics card.** Mesa and LLVM, on which the Debian package `libgbm1` depends, are left out: Chromium draws with SwiftShader, its own software renderer, which also runs WebGL. The image has the one file `libgbm.so.1` instead of the package, so `dpkg` and a security scanner do not list it.
- **Fonts.** [`docker/browser-fonts`](../../docker/browser-fonts/install.sh) installs them, and the image of Echopoint Cloud runs the same script, from the version of this module in its `go.mod`. `Arial`, `Helvetica` and `sans-serif` are Liberation Sans, `Times New Roman` and `serif` Liberation Serif, `Courier New` and `monospace` Liberation Mono: the widths of the fonts that they stand for. Arabic, Hindi and Thai have Noto Sans, Chinese, Japanese and Korean WenQuanYi Micro Hei, emoji Noto Color Emoji. They add 2.8 MB to download. A build ends with an error when a page would not get one of them ([`check.html`](../../docker/browser-fonts/check.html)), and the list of the fonts is made there.
  - A family that is not installed, such as `Verdana` or `Roboto`, gives way to the next one that the page names, as in every browser.
  - Micro Hei is one file of 2.3 MB for three languages, where Noto Sans CJK has 16 MB for each weight. Its bold is drawn by Chromium, and characters that China and Japan write differently have the Chinese form.
  - Other scripts, such as Tamil, Georgian and Armenian, still show as empty boxes, unless the page loads a font. To add one, build an image on this one with the font in `/usr/share/fonts`.
- **Commands.** Those of `debian:trixie-slim`, with `bash` and `apt-get`.

Run it as its own service with a runner label, not in place of the runner that takes every flow: a heavy page needs about 1 GB, and a browser that uses up the memory of a container must not end unrelated runs. Give it an init process (`docker run --init`, `init: true`), which reaps the processes that Chromium leaves behind.

At startup the runner starts a browser and closes it ([`node.NewBrowserHost`](../../pkg/node/browser_host.go)). If that fails, the runner exits instead of declaring a capability it does not have: every job routed to it would fail.

Without its own sandbox, which is the default, Chromium runs as the user of the runner with nothing between them. A page that uses a hole in Chromium can then read what that user can read: the runner's API key in its `.env` file, and other open browsers. Turn on `ECHOPOINT_BROWSER_SANDBOX` where the host allows it, keep the runner up to date, since it brings the Chromium build, and open pages that you trust.

Two gates keep a browser off every other runner, as for the [bash node](bash-node.md#bash-opt-in): Echopoint hands a job with a browser node only to a claim that declares `browser_node`, and a runner without the option fails the node with `BROWSER_NOT_ENABLED`. `controlplane.Capabilities()` never lists it. A library caller passes `runner.WithBrowsers(host)`, or sets `jobrunner.Config.Browsers` and adds `jobrunner.CapabilityBrowserNode`, `jobrunner.CapabilityBrowserPageSettings`, `jobrunner.CapabilityBrowserVideo` and `jobrunner.CapabilityBrowserPageErrors` to its claim.

## In a Cloud job

A Cloud job (`clouddial.Job()`) opens no private address, so its browser must not either. The node runs only when the caller passed a [`BrowserHost`](../../pkg/node/browser_host.go) **and** its `Network` is `public`. Otherwise it fails with `BROWSER_NEEDS_SELF_HOSTED_RUNNER` before anything starts.

These options of `node.BrowserOptions` are for such a host. A self-hosted runner sets none of them:

| Option | Meaning |
| --- | --- |
| `SkipStartCheck` | `NewBrowserHost` does not start a browser first. A process that runs one job starts the same browser right after. `Version()` is empty until the first browser has started; `browser_version` in a result is always that of its own browser. A Chromium that does not work fails the node with `BROWSER_START_FAILED`. |
| `MaxReceivedBytes`, `MaxSentBytes` | A budget for all connections of all browsers of the host together, for its whole life. 0 is no limit. |

The budget counts the bytes that go through the connections of `BrowserHost.dial`, with TLS and headers. When it is spent, every connection closes, a dial on its way ends and no new one starts. Each running browser node stops at once, without a picture of the failure, and fails with `BROWSER_NETWORK_LIMIT`; so does each later one of the host, before its browser starts. The page itself only sees a network error, so the step and the node name the limit instead.

## Data

| Field | Meaning |
| --- | --- |
| `steps` | Required, 1 to 200 [steps](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md). A key that no step has is refused, never ignored. At most 7 of them are `screenshot` steps, and all together take at most 1 MiB as YAML, the limit of a flow file. |
| `base_url` | Where relative addresses start. A template. |
| `device` | A phone, a tablet or a desktop, such as `Pixel 7`: its size, touch and user agent. The browser stays Chromium. |
| `viewport`, `locale`, `timezone` | For example `1280x720`, `fr-CA`, `Europe/Paris`. `viewport` wins over the size of `device`. |
| `color_scheme` | `light`, `dark` or `no-preference`. |
| `geolocation` | `{latitude, longitude}` in degrees. Pages may read it without asking. |
| `permissions` | What pages may do without asking: `background-sync`, `clipboard-read`, `clipboard-write`, `geolocation` (needs the field `geolocation`), `notifications`, `payment-handler`, `screen-wake-lock`, `storage-access`. |
| `clock` | The time that the pages see at the first step, such as `2026-12-24T09:00:00Z`. |
| `http_credentials` | `{username, password, origin}` for a site that asks for a login before it shows a page. `password` is one template, such as `{{site_password}}`: a password in the flow is refused. Only `origin`, or else the site of `base_url` or of the first `goto`, gets it. |
| `mocks` | Answers in place of the server, from the first step on, for requests of all pages. With the `mock` steps at most 50, and each at most 256 KiB once its names have values. |
| `video` | Records the page: `true`, or `{format, size, quality, fps, show_actions, with_secrets}`. Off by default. See [Video](#video). |
| `fail_on_page_errors` | Fails a step when a page has an error that no script has caught: `true`, or `{allow: [...]}` with at most 100 errors that are expected. Off by default. See [Errors of the page](#errors-of-the-page). |
| `overlays` | What can come over the page at any time, such as a cookie banner, and what to click then. At most 20. |
| `files` | Files for `upload` steps, at most 10, each `{filename, content, content_type, encoding}` with at most 1 MiB of `content`. `encoding` is `text` (default, a template) or `base64`. |
| `keep_downloads` | Which of the files that the pages download stay with the run: `without_secrets` (default), `all` or `none`. See [Downloads](#downloads). |
| `keep_session` | `true` publishes the secret output `session` when all steps have passed. See [Session](#session). |
| `session` | The session of an earlier browser node, as one reference: `{{sign-in.session}}`. The browser starts with it, signed in. |
| `timeout_ms` | Limit of all steps. Default 120000, allowed 1 to 600000. |

Except `files`, `keep_downloads`, `keep_session` and `session`, the fields have the names, the forms and the rules of the keys at the [top of a step file](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md#top-of-the-file). A step file has three more, which the node does not take: `name` (the node has a display name), `inputs` (the flow declares them) and `browser` (there is only Chromium).

Texts of steps, mocks, overlays, `http_credentials` and the errors to allow are templates. `{{name}}` is a value of the flow, resolved once before the first step; `{{steps.name}}` is a value that an earlier `read` step saved, so a node with the ID `steps` cannot be referenced here. A name without a value fails the node before the first step.

An upload never reads a file of the runner's host: `files` in a step names an entry of the node's `files`, and a path is refused. A mock has its content in the flow, never in a file.

`base_url`, `http_credentials`, `overlays`, `fail_on_page_errors` and all mocks have at most 4 MiB together once their names have values. In the `json` of a mock a value counts as JSON writes it, so a quote takes two bytes. A value that a step saves counts for nothing here, because nobody knows it before; saltimbanque limits each `mock` step to 4 MiB. The limits are there because the runner holds one copy of an answer for each request that waits for it: a page that asks 20,000 times at once for a mock of 256 KiB makes it take about 2 GB for some seconds.

saltimbanque knows more permissions. The node refuses those that give a page something of the runner's machine: `camera`, `microphone`, `midi`, `midi-sysex`, `local-fonts`, `local-network-access` and the sensors.

## Session

Each browser node starts with an empty browser. A flow that opens several pages as one person signs in once and hands the session on:

```yaml
nodes:
  sign-in:
    browser:
      base_url: https://shop.example
      keep_session: true
      steps:
        - goto: /sign-in
        - fill: textbox "Email"
          value: ada@shop.example
        - fill: textbox "Password"
          value: "{{password}}"
        - click: button "Sign in"
        - expect: heading "Orders"
    next: [orders, profile]
  orders:
    browser:
      base_url: https://shop.example
      session: "{{sign-in.session}}"
      steps:
        - goto: /orders
```

- **What it holds.** The cookies of every site, also those that no script can read, and the local storage of every site that a page of the node opened. It has no session storage and no IndexedDB: a site that keeps its sign-in there opens signed out.
- **A copy.** Several nodes can start with one session, also at the same time. What a page changes later stays in its own browser. The server knows only one session, so a sign-out in one browser can end it for all.
- **When.** The runner reads it when the last step ends, before it converts a video. End the steps with an `expect` of something that only a signed-in person sees. A failed node keeps none.
- **Limit.** 1 MiB as JSON, or else the node fails with `BROWSER_VALUES_TOO_LARGE`.
- **Only a reference.** `session` takes one reference and nothing else, so a session is never written in a flow. A flow that gets it from a function gives the output `secret: true`.

### What it hides

The whole session is a secret of the run, and so is each part of it that can be a token, because a page or an answer can show one alone:

- each word of 16 characters or more in a cookie or an entry of local storage, also inside JSON and in a cookie that is URL-encoded;
- each cookie of 6 characters or more that no script can read (`HttpOnly`).

A shorter word is a setting, such as a theme, and to mask it would hide that word everywhere. An address without a query stays readable too. An ID or a time of 16 characters is masked, although it is no secret: the runner cannot tell.

- **Pictures.** The node that keeps its session has none (`omitted: "may_show_secret"`): nobody knew the tokens when they were taken. So give the sign-in a node of its own. A node that starts with a session has pictures, with the tokens covered. A word of more than 4096 bytes is not searched for in the page.
- **Videos.** The run knows a secret from the sign-in on, so there is none without `with_secrets`.
- **More than 500 of them** are more than a run masks by value. Then the reports of the node that keeps the session and of those that start with it are [sealed](secret-redaction.md#learned-values): no steps and no pictures.

The code is in [`browser_session.go`](../../pkg/node/browser_session.go).

## Execution

- Each node starts its own Chromium with a new profile and ends it, so nothing passes from one run to the next. Chromium gets none of the runner's environment, which holds `ECHOPOINT_RUNNER_API_KEY`.
- Steps run in order and the first failure ends the node. A step is never retried: a click may have changed something. saltimbanque waits for elements by itself.
- Every connection goes through [`BrowserHost.dial`](../../pkg/node/browser_host.go): pages, redirects, iframes, scripts and WebSockets. The address is checked after name resolution, so a public name that leads to a refused address is refused too. Link-local addresses and cloud metadata services are refused under both policies. On a [tailnet](tailnet.md), pages reach the same hosts as request nodes.
- Nothing goes around that dialer. Chromium gets a proxy for every address, loopback too, and looks up no name itself, so `dns-prefetch` asks nobody. QUIC and the UDP of WebRTC are off, WebTransport does not work, and TURN over TCP goes through the proxy. Downloads, popups, workers and service workers go through it as pages do. [`browser_cloud_test.go`](../../pkg/node/browser_cloud_test.go) has a page that tries all of them. The proxy is not a sandbox: only the network of the host stops code that breaks out of Chromium.
- A redirect to a refused `https:` address fails with `BROWSER_STEP_FAILED` and `net::ERR_TUNNEL_CONNECTION_FAILED`: Chromium says no more. The address is not opened.
- A mock opens no other way: a request that it lets through (`delay` alone, `times` used up, a method that does not fit) and the target of a redirect that it answers with go through the same dialer.
- A mock with an answer never takes a request for a page, an iframe, a script or a worker. That one goes to the server, and the step has a warning.
- **Every node ends.** `timeout_ms` bounds the steps, also when the page hangs, opens windows or downloads without an end, or shows one `alert` after the other. The start of Chromium and that of the page have 30 seconds each. After the timeout come the picture of the failure, the title and the session, each with a limit of its own. A browser that is still busy 30 seconds after `timeout_ms` is closed under the steps; with a video, the conversion (2 minutes) and the time in which it shows actions come on top. A Chromium that does not close within 5 seconds is killed with all its processes, and the node waits at most a minute for that.
- `file:`, `chrome:` and other local addresses are refused.
- Page traffic does not count against the HTTP call limit, is not paced and is not in `http_calls`: one page can send a hundred requests. Connections are in the debug log.

## Result

The outputs, published for `{{node_id.title}}`-style references, and the body that assertions read:

```json
{"values": {"order": "A-1042"}, "final_url": "https://shop.example/paid", "title": "Paid", "duration_ms": 3120}
```

`values` holds what `read` steps saved, by `save_as`: `{{node_id.values.order}}`. They have at most 1 MiB together. A request node reports as much of a response body ([response size](http-calls.md#response-size)), and the values travel like it: in the event of the node and in the completion of the run. A body is cut there, but the next node reads the values, and half a value would be a wrong one. So over the limit the node fails with `BROWSER_VALUES_TOO_LARGE` and keeps none.

The page writes `title` and `final_url`, so they are cut: the title to 2048 characters, before it leaves the page, and the address to 2 KiB. A cut text ends with `…`, and assertions see the cut text too.

The result also has:

- `steps`: each step with its target, status (`passed`, `failed`, `skipped`, `not_run`), time, error and warnings. It names what was filled, never the value.
- `screenshots`: at most 8, from at most 7 `screenshot` steps and one named `failure` when a step fails. They are JPEG, at most 256 KiB each and 1 MiB together. One that stays larger is reported with `omitted: "too_large"` and no data, never cut. The picture of the failure is never left out for its size: it may take the whole 1 MiB, and is made smaller until it fits. With `device`, a picture that is too large gets half its size first, because a phone has up to nine pixels where a page without `device` has one. `omitted: "may_show_secret"` is explained under [Secrecy](#secrecy).
- `video`: the size and length of the [video](#video), or why there is none.
- `page_errors`: the [errors of the pages](#errors-of-the-page) that failed a step.
- `pages` that opened, `dialogs` that no step expected, `downloads` (name, address, size, and whether the content is [kept](#downloads)), and `browser_version`.

A failed node keeps its outputs, so an always-run node can read them.

Only a browser node at the top of a flow has steps and pictures in the report. The result of a loop, a poll or a module holds iterations, attempts or outputs, not the results of the nodes inside, so a browser node there leaves no picture, also not of its failure. To see the page of a failure, run the node at the top of a flow.

## Errors of the page

A page can look right while one of its scripts has failed. With `fail_on_page_errors`, a step fails when a page has an error during it that no script has caught, or a promise that is rejected and that nobody handles. [saltimbanque](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md#errors-of-the-page) says what counts and which step fails.

```yaml
fail_on_page_errors:
  allow:
    - "TypeError: x is null"        # the whole error, with its kind in front
    - {contains: was not hydrated}
    - {matches: '^ChunkLoadError: Loading chunk \d+ failed'}
```

`true` is stored as `{}`, and `false` like no key. A wrong key, such as `alow`, is refused.

The node fails with `BROWSER_PAGE_ERROR`, and the result lists the errors. `step` counts from 0, `page` is only there for a page that opened during the run, and `times` says how often the same error came from the same place:

```json
{"page_errors": [{"step": 1, "message": "TypeError: x is null", "times": 1, "url": "https://shop.example/app.js", "line": 12, "column": 7, "stack": "TypeError: x is null\n    at ..."}]}
```

- **A step that fails for a reason of its own** has both in its message. The code is that of its own reason for a check that fails, an address that is refused, a crash and the end of `timeout_ms`. Otherwise, such as for a click that finds no element, it is `BROWSER_PAGE_ERROR`: the error of the page is often the cause.
- **Limits.** The list has at most 50 errors, each text with at most 2 KiB. Only the first 10 have a `stack`. When there are more than 50, the step that failed has a warning with the number of the others.
- **In a loop, a poll or a module** the setting works too, but only the message of the failure tells of the error: their results have no place for the list, as for pictures.
- Errors that `allow` names, and errors without the setting, are nowhere in the result.

## Downloads

A click with `downloads: <name>` waits for the file that it starts. The result has the name that the page proposed, the address and the size. A file over 64 MiB fails the step, and so do files of one node over 256 MiB together. A download that no step declares is refused, with a warning.

The runner uploads the content to Echopoint when the steps have ended, also when one failed, and before the event of the node: `PUT /runner/jobs/{id}/nodes/{nodeId}/downloads/{step}`. The entry in `downloads` then has `kept: true`. Otherwise `omitted` says why nobody can open the file; the run does not fail for it:

| `omitted` | Why |
| --- | --- |
| `may_show_secret` | The run knows a secret, and the file has it or cannot be searched for it. See below. |
| `too_large` | The file has more than 50 MiB. |
| `too_many` | The node downloaded 8 files before this one. |
| `over_limit` | Echopoint answered 413: the file is larger than the license allows. |
| `off` | The node has `keep_downloads: none`. |
| `unavailable` | The upload did not work, as for a [video](#video), or the files of the node took more than 2 minutes. After the first such file, the node does not try the others. |
| `failed` | Anything else, such as a full disk. The log of the runner has the cause. |

`keep_downloads` says which files stay:

- `without_secrets`, the default. A file is given to others as it is, so nothing can be masked in it. In a run that knows a secret, a plain text file is searched for it, in the forms that masking by value finds. A file that is not plain text (a picture, a PDF, a ZIP file, UTF-16), and every file of a run with a secret that is known by name only, has `may_show_secret`. The search comes after the last step, so it knows a secret that a later step read. A secret in another encoding, such as Base64, is not found.
- `all` keeps the files of a run with secrets too. Everybody who can open the run can then read them. A [sealed](secret-redaction.md#learned-values) report still has no list of downloads, and no file is sent.
- `none` keeps no file.

Until the steps have ended, a file is on the disk of the runner without a name, at most 50 MiB for each of 8 files.

A library caller can take the content during the step instead: a [`node.BrowserDownloads`](../../pkg/node/browser_download.go) with `runner.WithBrowserDownloads`, or `jobrunner.Config.Downloads` for an [unrecorded job](unrecorded-jobs.md). Nothing is uploaded then, `keep_downloads` has no effect, and the result has neither `kept` nor `omitted`.

- The place gets the node, the number of the step and the content, not the name: the page chose the name, and it can hold a secret that the run learns only later. The masked result has it, under the same step. A name that has a secret in the form of a file name, such as `a_b` for `a:b`, is masked as a whole.
- A place that fails, such as with a full disk, changes neither the step nor its result.
- The content is not masked. A file can hold a secret as it is.
- As for videos, a node in a loop, a poll or a module saves nothing, because their results have no place for the name.

## Video

With `video`, the runner records the page from the first step to the last one, also when a step fails, and uploads the file to Echopoint. The settings are those of a [step file](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md#a-video-of-the-run):

| Setting | Meaning |
| --- | --- |
| `format` | `mp4` (default), as Chromium records it, with AV1. Safari plays it only on a machine with a decoder for AV1. Or `gif`, which plays everywhere and is much larger: a page that scrolls all the time fills 10 MiB in about 13 seconds. |
| `size` | The picture fits in it, in the shape of the page. The default is the size of the page. Half the width and height take about half the bytes. |
| `quality` | `high` (default), `medium` or `low`, which takes a fifth to a half of the bytes. In `low`, small text that moves can be misread, digits too. For a gif, 256, 64 or 16 colors. |
| `fps` | 1 to 60 pictures a second, for a gif to 50. The default is 25, for a gif 10. |
| `show_actions` | Shows the pointer, an outline and a label before each action. Each action takes about 0.6 seconds longer, which counts in `duration_ms`, and not for `timeout_ms`. |
| `with_secrets` | Records a run with secrets too. Everybody who can open the run then sees what the page shows of them. |

In the result:

```json
{"video": {"content_type": "video/mp4", "width": 1280, "height": 720, "duration_ms": 13700, "size": 240000}}
```

The bytes are never in the result, which travels in an event with a limit near 1 MiB. Without a file, `video` has only `omitted`, and for `no_converter` a `message` that says what to install:

| `omitted` | When |
| --- | --- |
| `may_show_secret` | The run knows a secret, or this node can still learn one, and `with_secrets` is not set. Nothing can cover a secret in a video. |
| `too_large` | The file has more than 50 MiB. The recording stops there. |
| `over_limit` | Echopoint answered 413: the file is larger than the license allows. |
| `no_converter` | A gif or a quality below `high` needs ffmpeg, and there is none, or for the quality one without `libaom-av1` and `libsvtav1`. |
| `unavailable` | The run has no place for videos, the runner stops, or the upload did not work: no store, a server that is down or silent, an Echopoint that does not know videos. |
| `failed` | Anything else, such as a full disk or a run that was cancelled. The log of the runner has the cause. |

A node that ran no step because it failed before, such as without a value for a name, has no `video`.

**A video never changes the step**: not its status, not its error, and not `duration_ms`, which leaves out the end of the recording, the conversion and the upload.

- **Where it goes.** The engine knows only an interface, [`node.BrowserVideos`](../../pkg/node/browser_video.go). A library caller gives one with `runner.WithBrowserVideos`; without it nothing is recorded. The self-hosted runtime and `jobrunner` upload with [`SaveNodeVideo`](../../internal/controlplane/video.go): `PUT /runner/jobs/{id}/nodes/{nodeId}/video?runner_id=...&boot_id=...`, with the credentials of the other calls of the job, before the event of the node. An [unrecorded job](unrecorded-jobs.md) gives them to `jobrunner.Config.Videos` instead.
- **How long that takes.** The browser is gone by then, and its place is free for the next one. All attempts have 2 minutes together. A server that has the file may be silent for 30 seconds, and is not asked again then. A failure that a redeploy explains is tried 4 times. The upload has connections of its own, so that a slow line does not hold up the heartbeats. A rejected lease or a cancel ends it. A stopping runner gives videos a quarter of `ECHOPOINT_SHUTDOWN_GRACE_PERIOD`, because the report of the run is worth more: then uploads and conversions end, nothing more is recorded, and the results say `unavailable`. A library caller gets the same with `node.ClosingBrowserVideos`.
- **Conversion.** A gif, and an mp4 below `high`, are made by ffmpeg after the last step, for 2 minutes at most, with one processor, and one at a time in the whole runner. A quality below `high` takes about 0.7 seconds for each second in which the page moves, a gif about 0.15. On a machine with one processor, a browser beside it is about 15 % slower meanwhile, and with two it is not. The browser and its place stay until the conversion ends, so another browser node can wait for them. `title` and `final_url` are those of the end of the steps, whatever the page does meanwhile. When a quality cannot be made, the video stays as recorded and the last step has a warning.
- **Disk.** The file is in the temporary folder without a name, so it is gone with the runner. Beside it, the profile of the browser holds the recording: up to 50 MiB, and 150 MiB when it is converted.
- **Several runs of a node.** A repeat, such as with `runner.Retry`, replaces the video, and the result describes the last one. **In a loop, a poll or a module nothing is recorded**, because their results have no place for the results of the nodes inside, as for [pictures](#result). The compiler of the flow file warns about it.
- The video shows the page that the node starts with, not one that a click opens.

## Errors

All are `spi.UserError`s.

| Code | When |
| --- | --- |
| `BROWSER_NOT_ENABLED` | The operator did not enable browser nodes, or a library caller did not pass `runner.WithBrowsers`. |
| `BROWSER_NEEDS_SELF_HOSTED_RUNNER` | The node ran in a Cloud job without a browser, or with one that may open private addresses. See [In a Cloud job](#in-a-cloud-job). |
| `BROWSER_NETWORK_LIMIT` | The browsers of the run received or sent more than their budget. See [In a Cloud job](#in-a-cloud-job). |
| `BROWSER_EXPECTATION_FAILED` | An `expect` step did not see what it wants. The message has what the page showed. |
| `BROWSER_PAGE_ERROR` | A page had an error that no script has caught, and `fail_on_page_errors` does not allow it. See [Errors of the page](#errors-of-the-page). |
| `BROWSER_STEP_FAILED` | Another step failed: no such element, several matches, covered, a page that did not load. |
| `BROWSER_TIMEOUT` | `timeout_ms` of the node ended. |
| `BROWSER_ADDRESS_REFUSED` | A step led to an address that the policy refuses. |
| `BROWSER_CRASHED` | The page or the browser crashed, most often for lack of memory. |
| `BROWSER_START_FAILED` | Chromium did not start, or did not open a page in time. |
| `BROWSER_CANCELLED` | The run was cancelled. |
| `BROWSER_VALUES_TOO_LARGE` | The `read` steps saved more than 1 MiB together, or the session of `keep_session` is larger than 1 MiB. |
| `BROWSER_INPUT_INVALID` | A value made a step or a page setting invalid, such as an address that is not http or https, an empty password, or a mock that is too large with it. Also a `session` that is not one. |
| `NODE_INPUT_VALIDATION_FAILED` | A template names an input or output that has no value. |

## Secrecy

The page gets every value that the run's [redaction](secret-redaction.md) masks before the first step, and each one that a parallel node learns later, at once ([`redact.Watch`](../../pkg/redact/context.go)). Pictures cover each text of the page that shows one, whether or not a step names it, and the field it was typed into. A picture that was taken before a parallel node learned a secret can show it.

- **The password of `http_credentials`** is a secret of the run from this node on, also when the flow does not declare it as one, and so is the header that carries it (`base64(username:password)`). Both are masked by value whatever their length ([`redact.LearnSecret`](../../pkg/redact/context.go)), so a password such as `demo` masks that text everywhere in the report, except in what the runner itself writes there, such as `status: passed`. This also holds when the node fails before a browser starts. Declare it as a secret input all the same: what an earlier node reported is not masked afterwards.
- **A secret in a mock** is masked where the report quotes the mock, and covered in the pictures of the page that shows it. The report never has the content of a mock.
- **`read` with `secret: true`** makes its value a secret output of the run: masked from then on, while later nodes still read it. A picture from before that step can show the value, so it has no data and `omitted: "may_show_secret"`. Read a secret as soon as the page shows it: when an earlier step fails, nobody knows the secret yet, and the picture and the error can show it.
- **A declared output with `secret: true`** can come from any part of the page, so its node keeps no picture. Its value is masked in all texts, also when the node fails after the read. When a step fails before the value was read, the report is sealed (below). To keep the steps and the covered pictures, use `secret: true` on the `read` step and `{{node_id.values.name}}` in the next node instead.
- **A secret too short to mask by value** is masked by name only. When a step or a file names one (`{{mint.pin}}`), or when the node reads one itself, the report is [sealed](secret-redaction.md#learned-values) like that of the node that produced it: no steps, no pictures, and `values`, `title`, `final_url` and the outputs that the node declares masked by name. If a step also failed, the error has the code and the step, not the reason, which could quote the page. For a `read` with `secret: true` the reason stays, because saltimbanque masks the value there. The message of a failed assertion leaves out the values it compared.

- **A [video](#video)** covers nothing. Without `with_secrets` there is none as soon as the run knows any secret, also one that this node does not use, and also one that a parallel node learns while the page is recorded: the recording ends and is deleted. A secret output of this node counts from the start. A video that was sent before a parallel node learned a secret can show it.

- **An [error of a page](#errors-of-the-page)** can quote any value of the run. Its text, its stack and the addresses are masked like the other texts, also when saltimbanque writes a secret of several lines on one line. A sealed report has no `page_errors`.

A text that is cut loses the first part of a secret at the cut too ([`redact.HideCut`](../../pkg/redact/context.go)), because masking by value would not find it.

Pixels are not searched: a secret that a page draws in a canvas, an image or a video shows in a screenshot, and so does one of fewer than four characters outside a field. A short secret output that the page shows although no step names it is not found either. Pictures cover up to about 4 MiB of secrets; a run with more fails its `screenshot` steps.

## What changed with saltimbanque v0.2.0

The runner used v0.1.0 before. A flow that was saved then runs as it did, with these differences:

| Where | v0.1.0 | v0.2.0 |
| --- | --- | --- |
| `upload` of a file without `content_type` | The page saw `text/plain; charset=utf-8` for a `.txt`, and the same for other text files | `text/plain`, as in a browser that a person uses |
| `upload` on a button that opens the file chooser | Failed: not a file field | Works |
| `click` with `dialog` when the page asks "Leave this page?" | The question was accepted and did not count, so the step failed with "opened no dialog" | It counts. `dismiss` stays on the page, `accept` leaves |
| `click` with `optional: true` while the page computes | Failed with "the page did not answer" | Waits for the page, longer than `timeout_ms` if it must, and is skipped |
| A check that fails while the page computes | "the page did not answer" | Waits for the page a moment longer, and says what it showed |
| Two matches of which the page is about to remove one | Could fail as ambiguous on a slow machine | Waits a moment longer |
| A second click on the same link within three seconds | Chromium could ignore it | Is followed |
| Pictures | Covered every password field | Cover only one that is visible and has a value |
| Texts of errors and warnings | | Some say more. Do not assert on them |
| Flow file: a value with ` #` behind it and spaces at the end of the line | Compiled, with the text before `#` | Refused, like one without the spaces: use quotes |

In the other direction nothing warns: a runner with v0.1.0 refuses the new verbs and keys of a step, but **ignores the new page settings without a word**. A request that a mock should answer then goes to the real server. Echopoint therefore hands a job with page settings only to a claim that declares `browser_page_settings` too, which this build does beside `browser_node`.

## What changed with saltimbanque v0.2.1

| Where | v0.2.0 | v0.2.1 |
| --- | --- | --- |
| A `mock` step while the page still loads something | A request that was already open could wait for ever, and the page never finished loading | It goes on to the server |
| A mock with only a `delay`, after another mock that fits the same request | Waited, then gave the answer of the other mock | Waits, then sends the request to the server |
| `http_credentials.origin` with a name or a password in it | Accepted | Refused. The message does not repeat the address |

## What changed with saltimbanque v0.3.0

It brings `video`. A runner before it ignores the setting without a word, so Echopoint hands a job with a video only to a claim that declares `browser_video` too.

## What changed with saltimbanque v0.4.0

It brings `fail_on_page_errors` and the step `go`, with `back` and `forward`. A runner before it refuses `go`, but ignores the setting without a word, so a test would pass that has to fail. Echopoint therefore hands a job with the setting only to a claim that declares `browser_page_errors` too. A flow without them runs as before.

## The session of a browser

A runner before `keep_session` and `session` ignores both without a word, and the pages would open signed out. Echopoint hands a job with one of them only to a claim that declares `browser_session` too.

## Flow files

The flow file writes the node as `browser:` ([flow files](flow-files.md#browser-steps)).

## Tests

[`browser_session_test.go`](../../pkg/node/browser_session_test.go) covers a session that signs in other browsers, what the report masks, and what is refused. [`browser_host_test.go`](../../pkg/node/browser_host_test.go) covers the address policy, the tailnet and the limits of screenshots; [`browser_node_test.go`](../../pkg/node/browser_node_test.go) validation, a full run, failures, the limits of texts and values, the time limit and a cancel; [`browser_data_test.go`](../../pkg/node/browser_data_test.go) the page settings, a web app with mocks on a phone, and that a mock opens no way around the address policy; [`browser_cloud_test.go`](../../pkg/node/browser_cloud_test.go) the rules of a Cloud job, its addresses and its budget, with [`browser_budget_test.go`](../../pkg/node/browser_budget_test.go) for the connections; [`browser_ends_test.go`](../../pkg/node/browser_ends_test.go) that every node ends and leaves no process, whatever the page or Chromium does; [`pkg/runner/browser_test.go`](../../pkg/runner/browser_test.go) that no secret is reported; [`browser_secrecy_test.go`](../../pkg/runner/browser_secrecy_test.go) and [`browser_settings_secrecy_test.go`](../../pkg/runner/browser_settings_secrecy_test.go) the rules under Secrecy, by the colors in the pictures; [`browser_page_errors_test.go`](../../pkg/node/browser_page_errors_test.go) the errors of pages, and `go`; [`browser_video_test.go`](../../pkg/node/browser_video_test.go) the video and each reason for none, [that of the runner package](../../pkg/runner/browser_video_test.go) parallel nodes, loops and masking, [`video_test.go`](../../internal/controlplane/video_test.go) the upload, and [that of the runtime](../../internal/runtime/browser_video_test.go) its order, a stop and a rejected lease; [`pkg/flowdsl/browser_test.go`](../../pkg/flowdsl/browser_test.go) the flow file.
