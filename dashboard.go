package main

import (
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"
)

type deviceRow struct {
	Client, ID, Last string
	Count            int
}
type overview struct {
	CSRF                    string
	Signed                  bool
	Day, Minute, Left, Busy int
	Input, Output           int64
	Devices                 []deviceRow
	Hours                   [24]int
	Start, Now              string
	Message                 string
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
		v.Devices = append(v.Devices, deviceRow{s.Client, id[:16], last, len(recent(s.Requests, t-60))})
	}
	sort.Slice(v.Devices, func(i, j int) bool { return v.Devices[i].ID < v.Devices[j].ID })
	return v
}

func (g *gateway) dashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	const name = "__Host-monitor"
	sign := func(n string) string { return g.sign("dashboard:" + g.hash + ":" + n) }
	cookie, _ := r.Cookie(name)
	signed := false
	if cookie != nil {
		n, mac, _ := strings.Cut(cookie.Value, ".")
		signed = challenge.MatchString(n) && equal(mac, sign(n))
	}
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
		c := &http.Cookie{Name: name, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1}
		if r.PostForm.Get("action") != "logout" {
			if !g.login.allow(6, time.Minute) {
				w.WriteHeader(429)
				v.Message = "Try again in one minute."
			} else if !equal(password(r.PostForm.Get("password"), g.salt), g.hash) || !equal(r.PostForm.Get("username"), g.user) {
				w.WriteHeader(401)
				v.Message = "Check your username and password."
			} else {
				n := random()
				c.Value = n + "." + sign(n)
				c.MaxAge = 34560000
			}
		}
		if v.Message == "" {
			http.SetCookie(w, c)
			http.Redirect(w, r, "/dashboard", 303)
			return
		}
		signed = false
	}
	if signed {
		v = g.overview(time.Now())
		v.CSRF = csrf
		w.Header().Set("Refresh", "30")
	}
	monitor.Execute(w, v)
}

var monitor = template.Must(template.New("monitor").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Kestrel · Monitor</title>
<style>
*{box-sizing:border-box}body{margin:0;background:#101b22;color:#eef6f5;font:16px/1.5 system-ui}main{max-width:970px;margin:auto;padding:3vw 5vw}header,.line{display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap}header{border-bottom:1px solid #37464e;padding-bottom:16px}strong{font-size:21px}b,a{color:#80e3c2}small,footer,label{color:#adc0ca}h1{font-size:clamp(28px,5vw,44px);letter-spacing:-.04em;margin:28px 0 8px}h2{font-size:19px;margin:32px 0 10px}button,input{font:inherit;border:1px solid #56717a;border-radius:7px;padding:8px 14px;background:transparent;color:inherit}button{cursor:pointer}button:hover,button:focus,.primary{background:#80e3c2;color:#10242a}input{display:block;width:100%;margin:5px 0 20px}section{margin:10vh auto;max-width:360px}.stats{display:grid;grid-template-columns:repeat(auto-fit,minmax(145px,1fr));gap:16px;margin:24px 0}.stats div{border-top:1px solid #42535b;padding-top:12px}output{display:block;font:24px monospace;margin-top:6px}.plot{display:flex;gap:1%;align-items:end;height:145px;border-bottom:1px solid #56717a;background:repeating-linear-gradient(#253740 0 1px,transparent 1px 25%)}.plot div{flex:1;text-align:center;min-width:0;font:12px monospace}.plot i{display:block;background:#80e3c2;border-radius:3px 3px 0 0;margin-top:4px}progress{width:100%;accent-color:#80e3c2}table{width:100%;text-align:left;border-collapse:collapse;white-space:nowrap}td,th{padding:10px 12px 10px 0;border-bottom:1px solid #37464e}footer{margin-top:32px;font-size:14px}em{color:#ffc476}
</style><main><header><strong><b>◢</b> Kestrel</strong>{{if .Signed}}<form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}"><button name="action" value="logout">Sign out</button></form>{{end}}</header>
{{if .Signed}}<div class="line"><h1>Gateway activity</h1><a href="/dashboard">Refresh</a></div>
<div class="line"><span>{{.Day}} of 300 requests · last 24 hours</span><b>{{.Left}} remaining</b></div><progress max="300" value="{{.Day}}"></progress>
{{if ge .Day 240}}<em>Daily quota is at least 80% used.</em>{{end}}
<div class="stats"><div>Last minute<output>{{.Minute}} / 20</output></div><div>In flight<output>{{.Busy}} / 3</output></div><div>Input tokens<output>{{.Input}}</output></div><div>Output tokens<output>{{.Output}}</output></div></div>
<small>Token totals since monitoring started</small>
<h2>Requests per hour</h2><div class="plot">{{range .Hours}}<div>{{if .}}{{.}}{{end}}<i style="height:clamp(2px, calc({{.}} * 4px), 118px)"></i></div>{{end}}</div>
<div class="line"><small>{{.Start}}</small><small>{{.Now}}</small></div>
<h2>App sessions · {{len .Devices}}</h2>{{if .Devices}}<div style="overflow:auto"><table><tr><th>Client</th><th>Session</th><th>Last request (UTC)</th><th>Last minute</th></tr>{{range .Devices}}<tr><td>{{.Client}}</td><td><code>{{.ID}}</code></td><td>{{.Last}}</td><td>{{.Count}} / 12</td></tr>{{end}}</table></div>{{else}}No app sessions yet.{{end}}
<footer>Updated {{.Now}} · Refreshes every 30 seconds · Quotas include failed attempts.</footer>
{{else}}<section><h1>Gateway monitor</h1><form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}"><p><em>{{.Message}}</em></p><label>Username<input name="username" autocomplete="username" required></label><label>Password<input name="password" type="password" autocomplete="current-password" required></label><button class="primary">Sign in</button></form></section>{{end}}</main></html>`))
