package main

import (
	"bytes"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"
)

type deviceRow struct {
	Client, ID, Last, Label, Key string
	Count                        int
}
type overview struct {
	Managing                bool
	CSRF                    string
	Signed                  bool
	Day, Minute, Left, Busy int
	Input, Output           int64
	Devices                 []deviceRow
	Hours                   [24]int
	Start, Now              string
	Message, Username       string
}

func (g *gateway) overview(now time.Time) overview {
	g.mu.Lock()
	defer g.mu.Unlock()
	t := now.Unix()
	day := recent(g.state.Requests, t-86400)
	v := overview{Signed: true, Day: len(day), Left: 300 - len(day), Minute: len(recent(day, t-60)), Busy: len(g.slots), Now: now.UTC().Format("15:04 UTC"), Start: now.Add(-24 * time.Hour).UTC().Format("Mon 15:04"), Input: g.state.Input, Output: g.state.Output}
	for _, at := range day {
		if at <= t {
			v.Hours[23-(t-at)/3600]++
		}
	}
	for id, s := range g.state.Sessions {
		if len(id) < 16 {
			continue
		}
		last := "No requests"
		if n := len(s.Requests); n > 0 {
			last = time.Unix(s.Requests[n-1], 0).UTC().Format("02 Jan 15:04")
		}
		v.Devices = append(v.Devices, deviceRow{Client: s.Client, ID: id[:16], Last: last, Label: s.Label, Key: id, Count: len(recent(s.Requests, t-60))})
	}
	sort.Slice(v.Devices, func(i, j int) bool { return v.Devices[i].ID < v.Devices[j].ID })
	return v
}

const browserCookie = "__Host-monitor"

func (g *gateway) browserMAC(n string) string {
	return g.sign("dashboard:" + g.hash + ":" + n)
}

func (g *gateway) setBrowserSession(w http.ResponseWriter, signedIn bool) {
	c := &http.Cookie{Name: browserCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1}
	if signedIn {
		n := random()
		c.Value = n + "." + g.browserMAC(n)
		c.MaxAge = 34560000
	}
	http.SetCookie(w, c)
}

func (g *gateway) browserSignedIn(r *http.Request) bool {
	cookie, err := r.Cookie(browserCookie)
	if err != nil {
		return false
	}
	n, mac, _ := strings.Cut(cookie.Value, ".")
	return challenge.MatchString(n) && equal(mac, g.browserMAC(n))
}

func (g *gateway) dashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; manifest-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	signed := g.browserSignedIn(r)
	const formCookie = "__Host-kestrel-form"
	nonce, err := r.Cookie(formCookie)
	if err != nil || !challenge.MatchString(nonce.Value) {
		nonce = &http.Cookie{Name: formCookie, Value: random(), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode}
		if r.Method == "GET" {
			http.SetCookie(w, nonce)
		}
	}
	csrf := g.sign("dashboard-form:" + nonce.Value)
	v := overview{CSRF: csrf}
	status := http.StatusOK
	if r.Method == "POST" {
		origin := r.Header.Get("Origin")
		site := r.Header.Get("Sec-Fetch-Site")
		parsed := form(w, r)
		trusted := origin == g.origin || ((origin == "" || origin == "null") && (site == "same-origin" || equal(r.PostForm.Get("csrf"), csrf)))
		if !parsed || !trusted || site == "cross-site" {
			nonce.Path = "/"
			nonce.Secure = true
			nonce.HttpOnly = true
			nonce.SameSite = http.SameSiteStrictMode
			http.SetCookie(w, nonce)
			v.Message = "Sign-in failed. Please try again using this form."
			w.WriteHeader(http.StatusForbidden)
			monitor.Execute(w, v)
			return
		}
		if r.PostForm.Has("session") {
			if !signed || !equal(r.PostForm.Get("csrf"), csrf) {
				fail(w, 403)
				return
			}
			action := r.PostForm.Get("action")
			if action == "delete" && r.PostForm.Get("confirm") != "yes" {
				fail(w, 400)
				return
			}
			status := g.manageSession(r.PostForm.Get("session"), action, r.PostForm.Get("label"))
			if status != http.StatusSeeOther {
				fail(w, status)
				return
			}
			http.Redirect(w, r, "/dashboard?manage=1#sessions", status)
			return
		}
		signIn := r.PostForm.Get("action") != "logout"
		if signIn {
			v.Username = r.PostForm.Get("username")
			if !g.login.allow(6, time.Minute) {
				status = http.StatusTooManyRequests
				v.Message = "Too many sign-in attempts. Wait one minute and try again."
			} else if !equal(password(r.PostForm.Get("password"), g.salt), g.hash) || !equal(v.Username, g.user) {
				status = http.StatusUnauthorized
				v.Message = "Incorrect username or password. Check your credentials and try again."
			}
		}
		if v.Message == "" {
			g.setBrowserSession(w, signIn)
			http.Redirect(w, r, "/dashboard", 303)
			return
		}
		signed = false
	}
	if signed {
		v = g.overview(time.Now())
		v.CSRF = csrf
		v.Managing = r.URL.Query().Get("manage") == "1"
		if !v.Managing {
			w.Header().Set("Refresh", "30")
		}
	}
	// Only GET renders without reflecting submitted form fields alongside CSRF.
	if r.Method == http.MethodGet {
		var buf bytes.Buffer
		if err := monitor.Execute(&buf, v); err != nil {
			fail(w, 500)
			return
		}
		writePayload(w, r, buf.Bytes())
		return
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	monitor.Execute(w, v)
}

var monitor = template.Must(template.New("monitor").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<meta name="theme-color" content="#F2F5F8" media="(prefers-color-scheme: light)">
<meta name="theme-color" content="#0D1520" media="(prefers-color-scheme: dark)">
<meta name="application-name" content="Kestrel">
<title>{{if .Signed}}Kestrel Monitor{{else}}Sign in to Kestrel Monitor{{end}}</title>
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
  --bar: #2B5B8A;
  --bar-grid: #E5ECF3;
  --amber: #D98E16;
  --focus: #2E6499;
  --focus-ring: rgba(46, 100, 153, 0.24);
  --danger-bg: #FEF2F2;
  --danger-border: #F5C2C0;
  --danger-ink: #991B1B;
  --warn-ink: #9A5B06;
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
    --bar: #68A0D8;
    --bar-grid: #1E2E40;
    --amber: #E6A024;
    --focus: #68A0D8;
    --focus-ring: rgba(104, 160, 216, 0.28);
    --danger-bg: rgba(42, 22, 25, 0.9);
    --danger-border: #692B31;
    --danger-ink: #FCA5A5;
    --warn-ink: #F3B958;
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
  background: linear-gradient(165deg, var(--sky-top) 0%, var(--sky-bottom) 100%);
  color: var(--ink);
  font-family: system-ui, -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
  line-height: 1.5;
  position: relative;
  overflow-x: hidden;
}
` + backdropCSS + `
.brand {
  display: flex;
  align-items: center;
  gap: 12px;
}
.brand-mark {
  width: 36px;
  height: 36px;
  flex: 0 0 36px;
  display: block;
}
.auth-main .brand-mark {
  width: 40px;
  height: 40px;
  flex: 0 0 40px;
  animation: kestrel-hover 6.5s ease-in-out infinite;
}
.brand-name {
  font-size: 1.0625rem;
  font-weight: 650;
  letter-spacing: -0.02em;
  color: var(--ink);
}
.auth-shell {
  min-height: 100svh;
  display: flex;
  justify-content: center;
  align-items: center;
  padding: 24px 16px 36px;
  position: relative;
  z-index: 1;
}
.auth-main {
  width: 100%;
  max-width: 404px;
  animation: kestrel-enter 0.46s cubic-bezier(0.22, 1, 0.36, 1) both;
}
.auth-main .brand { margin-bottom: 24px; }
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
.card-body { padding: 26px 24px 24px; }
.auth-main h1 {
  margin: 0 0 8px;
  font-size: 1.4375rem;
  font-weight: 650;
  line-height: 1.25;
  letter-spacing: -0.025em;
}
.lead { margin: 0 0 22px; font-size: 0.9375rem; color: var(--ink-muted); }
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
.login-form { display: flex; flex-direction: column; gap: 16px; }
.field { display: flex; flex-direction: column; gap: 6px; }
label { font-size: 0.875rem; font-weight: 600; color: var(--ink); }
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
  cursor: pointer;
}
.submit:hover { background: var(--accent-hover); }
.submit:focus-visible, .ghost:focus-visible, a:focus-visible { outline: 2px solid var(--focus); outline-offset: 2px; }
.dash { max-width: 960px; margin: 0 auto; padding: 24px 20px 44px; position: relative; z-index: 1; }
.dash-sky .sky-svg { opacity: 0.45; }
.topbar, .line { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
.topbar { border-bottom: 1px solid var(--border); padding-bottom: 16px; }
.ghost {
  font: inherit;
  font-size: 0.875rem;
  font-weight: 600;
  border: 1px solid var(--border-strong);
  border-radius: 8px;
  padding: 8px 14px;
  background: var(--surface);
  color: var(--ink);
  cursor: pointer;
}
.ghost:hover { border-color: var(--focus); }
.dash h1 { font-size: clamp(1.5rem, 4vw, 2.25rem); letter-spacing: -0.03em; margin: 24px 0 8px; }
.dash h2 { font-size: 1.0625rem; font-weight: 650; margin: 28px 0 12px; }
a { color: var(--focus); font-weight: 550; text-decoration: none; }
a:hover { text-decoration: underline; }
small, footer { color: var(--ink-subtle); }
.quota-val { color: var(--bar); font-weight: 650; }
.warn { display: block; margin-top: 8px; color: var(--warn-ink); font-style: normal; font-size: 0.9rem; font-weight: 550; }
.stats { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 14px; margin: 22px 0 10px; }
.stat { background: var(--surface); border: 1px solid var(--border); border-radius: 12px; padding: 14px 16px; }
.stat-label { font-size: 0.8125rem; color: var(--ink-muted); }
output { display: block; font: 600 1.45rem/1.3 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; margin-top: 6px; color: var(--ink); }
.plot-wrap { background: var(--surface); border: 1px solid var(--border); border-radius: 12px; padding: 18px 16px 12px; }
.plot { display: flex; gap: 1%; align-items: end; height: 145px; border-bottom: 1px solid var(--border-strong); background: repeating-linear-gradient(var(--bar-grid) 0 1px, transparent 1px 25%); }
.plot div { flex: 1; text-align: center; min-width: 0; font: 11px ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; color: var(--ink-subtle); }
.plot i { display: block; background: var(--bar); border-radius: 3px 3px 0 0; margin-top: 4px; }
progress { width: 100%; height: 10px; accent-color: var(--bar); margin-top: 8px; }
.device { background:var(--surface); border:1px solid var(--border); border-radius:12px; padding:16px; margin:10px 0; overflow-wrap:anywhere; }
.device small { display:block; margin-top:6px; }
.device form, .device details { margin-top:16px; }
.device .field { flex:1 1 200px; min-width:0; }
.device summary { color:var(--warn-ink); cursor:pointer; }
.device button { min-height:42px; }
footer { margin-top: 28px; font-size: 0.8125rem; }
@media (max-width: 420px) {
  .auth-shell { align-items: flex-start; padding-top: 28px; }
  .card-body { padding: 22px 18px 20px; }
}
@media (prefers-reduced-motion: reduce) {
  *, *::before, *::after { animation: none !important; transition: none !important; }
}
</style>
</head>
<body>
{{if .Signed}}
<div class="dash-sky">` + backdropHTML + `</div>
<main class="dash">
  <header class="topbar">
    <div class="brand">` + brandMarkHTML + `<span class="brand-name">Kestrel</span></div>
    <form method="post" action="/dashboard"><input type="hidden" name="csrf" value="{{.CSRF}}"><button type="submit" name="action" value="logout" class="ghost">Sign out</button></form>
  </header>
  <div class="line"><h1>Gateway activity</h1><a href="/dashboard">Refresh</a></div>
  <div class="line"><span>{{.Day}} of 300 requests in the last 24 hours</span><span class="quota-val">{{.Left}} remaining</span></div>
  <progress max="300" value="{{.Day}}"></progress>
  {{if ge .Day 240}}<em class="warn">Daily quota is at least 80% used.</em>{{end}}
  <div class="stats">
    <div class="stat"><span class="stat-label">Last minute</span><output>{{.Minute}} / 20</output></div>
    <div class="stat"><span class="stat-label">In flight</span><output>{{.Busy}} / 3</output></div>
    <div class="stat"><span class="stat-label">Input tokens</span><output>{{.Input}}</output></div>
    <div class="stat"><span class="stat-label">Output tokens</span><output>{{.Output}}</output></div>
  </div>
  <small>Token totals since monitoring started</small>
  <h2>Requests per hour</h2>
  <div class="plot-wrap">
    <div class="plot">{{range .Hours}}<div>{{if .}}{{.}}{{end}}<i style="height:clamp(2px, calc({{.}} * 4px), 118px)"></i></div>{{end}}</div>
    <div class="line" style="margin-top:8px"><small>{{.Start}}</small><small>{{.Now}}</small></div>
  </div>
  <div class="line" id="sessions"><h2>App sessions ({{len .Devices}})</h2>
    {{if .Managing}}<a href="/dashboard#sessions">Done</a>{{else if .Devices}}<a href="/dashboard?manage=1#sessions">Manage sessions</a>{{end}}
  </div>
  {{if .Devices}}
  {{if .Managing}}<small>Reset clears the session's last-minute count and last request time. Account quotas and token totals stay unchanged.</small>{{end}}
  {{range .Devices}}
  <article class="device">
    <div class="line"><strong>{{if .Label}}{{.Label}} &middot; {{end}}{{.Client}}</strong><span class="quota-val">{{.Count}} / 12 last minute</span></div>
    <small><code>{{.ID}}</code> &middot; {{.Last}}{{if ne .Last "No requests"}} UTC{{end}}</small>
    {{if $.Managing}}
    <form method="post" action="/dashboard">
      <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="session" value="{{.Key}}">
      <div class="line"><label class="field">Session name<input type="text" name="label" maxlength="60" value="{{.Label}}" placeholder="e.g. Personal phone"></label>
      <button class="ghost" name="action" value="rename">Save name</button></div>
    </form>
    <form method="post" action="/dashboard">
      <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="session" value="{{.Key}}">
      <button class="ghost" name="action" value="reset">Reset usage</button>
    </form>
    <details><summary>Delete session</summary>
      <form class="line" method="post" action="/dashboard">
        <input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="session" value="{{.Key}}">
        <label><input type="checkbox" name="confirm" value="yes" required> Revoke access and require sign-in again</label>
        <button class="ghost" name="action" value="delete">Confirm deletion</button>
      </form>
    </details>
    {{end}}
  </article>
  {{end}}
  {{else}}<p class="lead">No app sessions yet.</p>{{end}}
  <footer>Updated {{.Now}}. {{if .Managing}}Auto-refresh paused while managing sessions.{{else}}Refreshes every 30 seconds.{{end}} Quotas include failed attempts.</footer>
</main>
{{else}}
` + backdropHTML + `
<div class="auth-shell">
  <main class="auth-main">
    <header class="brand">` + brandMarkHTML + `<span class="brand-name">Kestrel</span></header>
    <section class="card" aria-labelledby="monitor-heading">
      <div class="crest" aria-hidden="true"></div>
      <div class="card-body">
        <h1 id="monitor-heading">Gateway monitor</h1>
        <p class="lead">Sign in with your Kestrel account to view rolling quotas and active app sessions.</p>
        {{- if .Message}}
        <div class="alert" role="alert">{{.Message}}</div>
        {{- end}}
        <form id="login-form" name="login" class="login-form" method="post" action="/dashboard" autocomplete="on"><input type="hidden" name="csrf" value="{{.CSRF}}">
          <div class="field">
            <label for="username">Username</label>
            <input id="username" name="username" type="text" inputmode="text" autocomplete="username" autocapitalize="none" autocorrect="off" spellcheck="false" enterkeyhint="next"{{if .Username}} value="{{.Username}}"{{end}} required>
          </div>
          <div class="field">
            <label for="password">Password</label>
            <input id="password" name="password" type="password" autocomplete="current-password" autocapitalize="none" autocorrect="off" spellcheck="false" enterkeyhint="go" required>
          </div>
          <button type="submit" class="submit">Sign in</button>
        </form>
      </div>
    </section>
  </main>
</div>
{{end}}
</body>
</html>
`))
