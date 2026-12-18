package main

import (
	"bytes"
	_ "embed"
	"html/template"
	"net/http"
)

var (
	//go:embed assets/icon.svg
	iconSVG []byte
	//go:embed assets/favicon.ico
	iconICO []byte
	//go:embed assets/favicon-32.png
	icon32PNG []byte
	//go:embed assets/apple-touch-icon.png
	appleTouchIconPNG []byte
	//go:embed assets/icon-192.png
	icon192PNG []byte
	//go:embed assets/icon-512.png
	icon512PNG []byte
)

var siteManifest = []byte(`{"name":"Kestrel","short_name":"Kestrel","description":"Personal Android OAuth and OpenAI Responses gateway","start_url":"/","display":"standalone","theme_color":"#14202E","background_color":"#F2F5F8","icons":[{"src":"/icon-192.png","sizes":"192x192","type":"image/png"},{"src":"/icon-512.png","sizes":"512x512","type":"image/png"}]}`)

const htmlCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; manifest-src 'self'; frame-ancestors 'none'; base-uri 'none'"

const backdropCSS = `
.sky {
  position: fixed;
  inset: 0;
  z-index: 0;
  pointer-events: none;
  overflow: hidden;
}
.sky-glow {
  position: absolute;
  border-radius: 50%;
  filter: blur(72px);
  will-change: transform, opacity;
}
.sky-glow-amber {
  width: min(62vw, 560px);
  height: min(62vw, 560px);
  top: -16%;
  right: -10%;
  background: radial-gradient(circle, var(--glow-amber) 0%, transparent 70%);
  animation: drift-amber 19s ease-in-out infinite alternate;
}
.sky-glow-steel {
  width: min(72vw, 680px);
  height: min(72vw, 680px);
  bottom: -24%;
  left: -14%;
  background: radial-gradient(circle, var(--glow-steel) 0%, transparent 72%);
  animation: drift-steel 23s ease-in-out infinite alternate;
}
.sky-svg {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
}
.sky-arc {
  fill: none;
  stroke: var(--arc-stroke);
  stroke-width: 1;
}
.sky-arc-dash {
  fill: none;
  stroke: var(--arc-stroke);
  stroke-width: 1.2;
  stroke-dasharray: 4 10;
  transform-box: fill-box;
  transform-origin: center;
  animation: sky-spin 90s linear infinite;
}
.stream-base {
  fill: none;
  stroke: var(--stream-base);
  stroke-width: 1.25;
}
.stream-flow {
  fill: none;
  stroke-linecap: round;
  stroke-width: 1.6;
  stroke-dasharray: 180 1820;
  stroke-dashoffset: 2000;
  animation: windstream var(--dur, 14s) linear var(--delay, 0s) infinite;
}
.stream-cool { stroke: var(--stream-cool); }
.stream-warm { stroke: var(--stream-warm); stroke-width: 1.85; }
.sky-ridge { fill: var(--ridge-fill); }
@keyframes drift-amber {
  0% { transform: translate3d(0, 0, 0) scale(1); opacity: 0.82; }
  100% { transform: translate3d(-44px, 34px, 0) scale(1.1); opacity: 1; }
}
@keyframes drift-steel {
  0% { transform: translate3d(0, 0, 0) scale(1); opacity: 0.85; }
  100% { transform: translate3d(52px, -36px, 0) scale(1.08); opacity: 1; }
}
@keyframes sky-spin {
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
}
@keyframes windstream {
  from { stroke-dashoffset: 2000; }
  to { stroke-dashoffset: 0; }
}
@keyframes crest-glide {
  0%, 58% { transform: translateX(-140%); opacity: 0; }
  72% { opacity: 1; }
  100% { transform: translateX(340%); opacity: 0; }
}
@keyframes kestrel-hover {
  0%, 100% { transform: translateY(0); }
  50% { transform: translateY(-2.5px); }
}
@keyframes kestrel-enter {
  from { transform: translateY(8px); }
  to { transform: translateY(0); }
}
`

const backdropHTML = `<div class="sky" aria-hidden="true">
  <div class="sky-glow sky-glow-amber"></div>
  <div class="sky-glow sky-glow-steel"></div>
  <svg class="sky-svg" viewBox="0 0 1440 900" preserveAspectRatio="xMidYMid slice">
    <circle class="sky-arc" cx="1110" cy="210" r="190"/>
    <circle class="sky-arc-dash" cx="1110" cy="210" r="300"/>
    <circle class="sky-arc" cx="1110" cy="210" r="440"/>
    <path class="stream-base" d="M-120 690 C 260 620, 560 470, 930 330 C 1150 245, 1310 175, 1560 95"/>
    <path class="stream-flow stream-cool" style="--dur:13s;--delay:-2s" d="M-120 690 C 260 620, 560 470, 930 330 C 1150 245, 1310 175, 1560 95"/>
    <path class="stream-base" d="M-140 540 C 240 480, 520 350, 880 230 C 1110 155, 1300 95, 1560 25"/>
    <path class="stream-flow stream-warm" style="--dur:17s;--delay:-7s" d="M-140 540 C 240 480, 520 350, 880 230 C 1110 155, 1300 95, 1560 25"/>
    <path class="stream-base" d="M-100 820 C 310 740, 650 580, 1020 440 C 1220 365, 1360 305, 1560 235"/>
    <path class="stream-flow stream-cool" style="--dur:15s;--delay:-10s" d="M-100 820 C 310 740, 650 580, 1020 440 C 1220 365, 1360 305, 1560 235"/>
    <path class="stream-base" d="M-120 360 C 240 315, 510 210, 860 110 C 1080 48, 1290 -5, 1540 -45"/>
    <path class="stream-flow stream-cool" style="--dur:19s;--delay:-4s" d="M-120 360 C 240 315, 510 210, 860 110 C 1080 48, 1290 -5, 1540 -45"/>
    <path class="stream-base" d="M40 930 C 440 810, 770 675, 1120 535 C 1290 468, 1410 415, 1580 355"/>
    <path class="stream-flow stream-warm" style="--dur:16s;--delay:-12s" d="M40 930 C 440 810, 770 675, 1120 535 C 1290 468, 1410 415, 1580 355"/>
    <path class="sky-ridge" d="M0 900 L0 790 L260 725 L520 778 L860 690 L1180 752 L1440 668 L1440 900 Z"/>
  </svg>
</div>`

const sharedHead = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="theme-color" content="#F2F5F8" media="(prefers-color-scheme: light)">
<meta name="theme-color" content="#0D1520" media="(prefers-color-scheme: dark)">
<meta name="application-name" content="Kestrel">
<link rel="icon" href="/favicon.ico" sizes="32x32">
<link rel="icon" href="/favicon.svg" type="image/svg+xml">
<link rel="icon" href="/favicon-32.png" type="image/png" sizes="32x32">
<link rel="apple-touch-icon" href="/apple-touch-icon.png">
<link rel="manifest" href="/site.webmanifest">
<style>
:root {
  --bg: #EBF0F6;
  --surface: #FFFFFF;
  --surface-glass: rgba(255, 255, 255, 0.92);
  --ink: #14202E;
  --ink-muted: #4D6073;
  --ink-subtle: #64768A;
  --border: rgba(182, 198, 214, 0.75);
  --border-strong: #B6C5D4;
  --input-bg: rgba(248, 250, 252, 0.9);
  --accent: #14202E;
  --accent-hover: #21354C;
  --accent-ink: #F6F9FC;
  --amber: #D98E16;
  --chip-bg: #E2ECF6;
  --chip-ink: #14202E;
  --focus: #2E6499;
  --focus-ring: rgba(46, 100, 153, 0.24);
  --danger-bg: #FEF2F2;
  --danger-border: #F5C2C0;
  --danger-ink: #991B1B;
  --card-shadow: 0 22px 54px -18px rgba(18, 34, 52, 0.16), 0 1px 0 rgba(255, 255, 255, 0.8) inset;
  --sky-top: #E6EEF6;
  --sky-bottom: #F5F8FB;
  --glow-amber: rgba(224, 150, 28, 0.15);
  --glow-steel: rgba(48, 106, 166, 0.14);
  --stream-base: rgba(30, 58, 90, 0.10);
  --stream-cool: rgba(46, 100, 153, 0.42);
  --stream-warm: rgba(217, 142, 22, 0.55);
  --arc-stroke: rgba(30, 58, 90, 0.10);
  --ridge-fill: rgba(30, 52, 75, 0.06);
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #09111B;
    --surface: #14202E;
    --surface-glass: rgba(16, 27, 40, 0.88);
    --ink: #EEF3F8;
    --ink-muted: #A4B6C8;
    --ink-subtle: #7D93A8;
    --border: rgba(60, 86, 114, 0.48);
    --border-strong: #374E68;
    --input-bg: rgba(11, 20, 31, 0.78);
    --accent: #F0F5FA;
    --accent-hover: #DCE7F2;
    --accent-ink: #0E1925;
    --amber: #E6A024;
    --chip-bg: #1F3247;
    --chip-ink: #EEF3F8;
    --focus: #68A0D8;
    --focus-ring: rgba(104, 160, 216, 0.28);
    --danger-bg: rgba(42, 22, 25, 0.9);
    --danger-border: #692B31;
    --danger-ink: #FCA5A5;
    --card-shadow: 0 28px 68px -18px rgba(3, 8, 15, 0.72), 0 1px 0 rgba(255, 255, 255, 0.06) inset;
    --sky-top: #0B1522;
    --sky-bottom: #080F18;
    --glow-amber: rgba(230, 160, 36, 0.14);
    --glow-steel: rgba(68, 130, 194, 0.22);
    --stream-base: rgba(148, 188, 226, 0.09);
    --stream-cool: rgba(114, 174, 232, 0.52);
    --stream-warm: rgba(230, 160, 36, 0.62);
    --arc-stroke: rgba(148, 188, 226, 0.09);
    --ridge-fill: rgba(26, 46, 68, 0.34);
  }
}
*, *::before, *::after { box-sizing: border-box; }
html { -webkit-text-size-adjust: 100%; }
body {
  margin: 0;
  min-height: 100svh;
  font-family: system-ui, -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  background: linear-gradient(165deg, var(--sky-top) 0%, var(--sky-bottom) 100%);
  color: var(--ink);
  line-height: 1.5;
  display: flex;
  justify-content: center;
  align-items: center;
  padding: 24px 16px 36px;
  position: relative;
  overflow-x: hidden;
}
` + backdropCSS + `
main {
  width: 100%;
  max-width: 404px;
  position: relative;
  z-index: 1;
  animation: kestrel-enter 0.46s cubic-bezier(0.22, 1, 0.36, 1) both;
}
.brand {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-bottom: 24px;
}
.brand-mark {
  width: 40px;
  height: 40px;
  flex: 0 0 40px;
  display: block;
  animation: kestrel-hover 6.5s ease-in-out infinite;
}
.brand-name {
  font-size: 1.0625rem;
  font-weight: 650;
  letter-spacing: -0.02em;
  color: var(--ink);
}
.card {
  background: var(--surface-glass);
  backdrop-filter: blur(22px) saturate(140%);
  -webkit-backdrop-filter: blur(22px) saturate(140%);
  border: 1px solid var(--border);
  border-radius: 14px;
  box-shadow: var(--card-shadow);
  overflow: hidden;
}
.crest {
  height: 3px;
  position: relative;
  overflow: hidden;
  background: linear-gradient(90deg, #1E344B 0%, #1E344B 76%, var(--amber) 76%, var(--amber) 100%);
}
.crest::after {
  content: "";
  position: absolute;
  inset: 0;
  width: 36%;
  background: linear-gradient(90deg, transparent, rgba(255, 224, 160, 0.72), transparent);
  transform: translateX(-140%);
  animation: crest-glide 7s ease-in-out infinite;
}
.card-body {
  padding: 26px 24px 24px;
}
h1 {
  margin: 0 0 10px;
  font-size: 1.4375rem;
  font-weight: 650;
  line-height: 1.25;
  letter-spacing: -0.025em;
  color: var(--ink);
}
.client {
  display: inline-block;
  padding: 1px 9px 2px;
  margin-left: 2px;
  border-radius: 7px;
  background: var(--chip-bg);
  color: var(--chip-ink);
  font-weight: 650;
  font-size: 0.92em;
  vertical-align: baseline;
  word-break: break-word;
}
.lead {
  margin: 0 0 22px;
  font-size: 0.9375rem;
  color: var(--ink-muted);
}
.alert {
  margin: 0 0 18px;
  padding: 12px 14px;
  border-radius: 10px;
  border: 1px solid var(--danger-border);
  background: var(--danger-bg);
  color: var(--danger-ink);
  font-size: 0.875rem;
  line-height: 1.45;
}
form {
  display: flex;
  flex-direction: column;
  gap: 16px;
}
.field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
label {
  font-size: 0.875rem;
  font-weight: 600;
  color: var(--ink);
}
input[type="text"],
input[type="password"] {
  width: 100%;
  min-height: 48px;
  padding: 11px 42px 11px 14px;
  font-family: inherit;
  font-size: 1rem;
  line-height: 1.4;
  color: var(--ink);
  background: var(--input-bg);
  border: 1px solid var(--border-strong);
  border-radius: 10px;
  transition: border-color 0.14s ease, box-shadow 0.14s ease, background-color 0.14s ease;
}
input[type="text"]:focus,
input[type="password"]:focus {
  outline: none;
  border-color: var(--focus);
  box-shadow: 0 0 0 3px var(--focus-ring);
  background: var(--surface);
}
input:-webkit-autofill,
input:-webkit-autofill:hover,
input:-webkit-autofill:focus {
  -webkit-text-fill-color: var(--ink);
  box-shadow: 0 0 0 1000px var(--input-bg) inset;
  caret-color: var(--ink);
}
input:-webkit-autofill:focus {
  box-shadow: 0 0 0 1000px var(--surface) inset, 0 0 0 3px var(--focus-ring);
}
.submit {
  margin-top: 6px;
  width: 100%;
  min-height: 48px;
  padding: 12px 18px;
  border: 0;
  border-radius: 10px;
  background: var(--accent);
  color: var(--accent-ink);
  font-family: inherit;
  font-size: 0.96875rem;
  font-weight: 600;
  letter-spacing: -0.01em;
  cursor: pointer;
  transition: background-color 0.14s ease, transform 0.08s ease;
}
.submit:hover { background: var(--accent-hover); }
.submit:active { transform: translateY(1px); }
.submit:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 2px;
}
.footnote {
  margin: 16px 4px 0;
  font-size: 0.8125rem;
  color: var(--ink-subtle);
}
.meta-list {
  margin: 18px 0 0;
  padding: 16px 0 0;
  border-top: 1px solid var(--border);
  display: grid;
  gap: 8px;
  font-size: 0.875rem;
  color: var(--ink-muted);
}
.meta-row {
  display: flex;
  justify-content: space-between;
  gap: 12px;
}
.meta-row dt { color: var(--ink-subtle); }
.meta-row dd { margin: 0; font-weight: 550; color: var(--ink); text-align: right; }
@media (max-width: 420px) {
  body { align-items: flex-start; padding-top: 28px; }
  .card-body { padding: 22px 18px 20px; }
}
@media (prefers-reduced-motion: reduce) {
  *, *::before, *::after { animation: none !important; transition: none !important; }
}
</style>`

const brandMarkHTML = `<svg class="brand-mark" viewBox="0 0 64 64" fill="none" aria-hidden="true">
  <defs>
    <linearGradient id="kestrel-bg" x1="32" y1="0" x2="32" y2="64" gradientUnits="userSpaceOnUse">
      <stop stop-color="#1E344B"/>
      <stop offset="1" stop-color="#0E1925"/>
    </linearGradient>
  </defs>
  <rect width="64" height="64" rx="15" fill="url(#kestrel-bg)"/>
  <rect x="0.75" y="0.75" width="62.5" height="62.5" rx="14.25" stroke="#FFFFFF" stroke-opacity="0.11" stroke-width="1.5"/>
  <path d="M13 13.5L36.5 22L28 30.5L13 13.5Z" fill="#7094B8"/>
  <path d="M44.5 20.4C49.2 20.4 52.8 22.3 53.5 25.4C51.6 24.4 49.4 24.3 47 25L44.5 20.4Z" fill="#E6A024"/>
  <path d="M10.5 22L34.5 24.2L40.8 19.6C43.2 18.2 46 19 47.4 21.4L44.2 26.8C40.4 34.4 33 41 22.5 44.5L13.5 52L18.5 38.2L10.5 22Z" fill="#F6F9FC"/>
  <path d="M18.5 38.2L37.5 30C33.8 36.8 28.5 42 22.5 44.5L13.5 52L18.5 38.2Z" fill="#C4D6E8"/>
  <path d="M40.6 21.6L44 22.1L41.8 23.6L40.6 21.6Z" fill="#0E1925"/>
</svg>`

var loginPage = template.Must(template.New("login").Parse(sharedHead + `
<title>Sign in to Kestrel</title>
</head>
<body>
` + backdropHTML + `
<main>
  <header class="brand">
    ` + brandMarkHTML + `
    <span class="brand-name">Kestrel</span>
  </header>
  <section class="card" aria-labelledby="auth-heading">
    <div class="crest" aria-hidden="true"></div>
    <div class="card-body">
      <h1 id="auth-heading">Authorize <span class="client">{{.Client}}</span></h1>
      <p class="lead">Allow <strong>{{.Client}}</strong> to make OpenAI requests until you revoke access. Continue only if you started sign-in in this app.</p>
      {{- if .Error}}
      <div class="alert" role="alert">{{.Error}}</div>
      {{- end}}
      <form id="login-form" name="login" method="post" action="{{.Action}}" autocomplete="on">
        {{if .Signed}}
        <button type="submit" class="submit" name="action" value="allow">Allow</button>
        {{else}}
        <div class="field">
          <label for="username">Username</label>
          <input id="username" name="username" type="text" inputmode="text" autocomplete="username" autocapitalize="none" autocorrect="off" spellcheck="false" enterkeyhint="next"{{if .Username}} value="{{.Username}}"{{end}} required>
        </div>
        <div class="field">
          <label for="password">Password</label>
          <input id="password" name="password" type="password" autocomplete="current-password" autocapitalize="none" autocorrect="off" spellcheck="false" enterkeyhint="go" required>
        </div>
        <button type="submit" class="submit">Sign in and allow</button>
        {{end}}
      </form>
    </div>
  </section>
  <p class="footnote">Access remains active until revoked from the app or by rotating the token secret.</p>
</main>
</body>
</html>
`))

var homePage = template.Must(template.New("home").Parse(sharedHead + `
<title>Kestrel</title>
</head>
<body>
` + backdropHTML + `
<main>
  <header class="brand">
    ` + brandMarkHTML + `
    <span class="brand-name">Kestrel</span>
  </header>
  <section class="card" aria-labelledby="home-heading">
    <div class="crest" aria-hidden="true"></div>
    <div class="card-body">
      <h1 id="home-heading">Kestrel Gateway</h1>
      <p class="lead">Personal OAuth and OpenAI Responses gateway for trusted Android apps. Start sign-in from your app to open an authorization session.</p>
      <dl class="meta-list">
        <div class="meta-row"><dt>Authentication</dt><dd>OAuth 2.0 + PKCE</dd></div>
        <div class="meta-row"><dt>Session access</dt><dd>Active until revoked</dd></div>
        <div class="meta-row"><dt>Monitor</dt><dd><a href="/dashboard" style="color:var(--focus);text-decoration:none">Open dashboard</a></dd></div>
      </dl>
    </div>
  </section>
</main>
</body>
</html>
`))

type loginView struct {
	Signed   bool
	Client   string
	Action   string
	Username string
	Error    string
}

func renderHTML(w http.ResponseWriter, r *http.Request, status int, t *template.Template, data any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		fail(w, http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", htmlCSP)
	w.WriteHeader(status)
	if r.Method != "HEAD" {
		_, _ = buf.WriteTo(w)
	}
}

func serveAsset(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	if r.Method != "HEAD" {
		_, _ = w.Write(body)
	}
}
