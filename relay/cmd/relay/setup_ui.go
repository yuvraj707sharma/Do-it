package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"

	"duit.company/relay/internal/config"
	"duit.company/relay/internal/session"
	"duit.company/relay/internal/store"
)

func randomHexSecret(numBytes int) string {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// ensureLocalEnvKeys makes first-run self-hosting effortless by auto-generating missing
// local encryption and gateway secrets into .env when starting outside strict test environments.
func ensureLocalEnvKeys() {
	envPath := ".env"
	existingRaw, _ := os.ReadFile(envPath)
	lines := []string{}
	present := map[string]string{}
	if len(existingRaw) > 0 {
		for _, ln := range strings.Split(strings.ReplaceAll(string(existingRaw), "\r\n", "\n"), "\n") {
			lines = append(lines, ln)
			tr := strings.TrimSpace(ln)
			if tr == "" || strings.HasPrefix(tr, "#") {
				continue
			}
			if parts := strings.SplitN(tr, "=", 2); len(parts) == 2 {
				k := strings.TrimSpace(parts[0])
				v := strings.Trim(strings.TrimSpace(parts[1]), `"'`)
				present[k] = v
			}
		}
	}

	getVal := func(k string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return present[k]
	}

	updated := false
	ensureKey := func(k string) string {
		if v := getVal(k); v != "" {
			_ = os.Setenv(k, v)
			return v
		}
		val := randomHexSecret(32)
		if val == "" {
			return ""
		}
		_ = os.Setenv(k, val)
		lines = append(lines, fmt.Sprintf("%s=%s", k, val))
		present[k] = val
		updated = true
		return val
	}

	encKey := getVal("TOKEN_ENCRYPTION_KEY")
	if encKey == "" {
		encKey = getVal("SESSION_ENCRYPTION_KEY")
	}
	if len(encKey) < 32 {
		encKey = randomHexSecret(32)
		_ = os.Setenv("SESSION_ENCRYPTION_KEY", encKey)
		_ = os.Setenv("TOKEN_ENCRYPTION_KEY", encKey)
		lines = append(lines, "SESSION_ENCRYPTION_KEY="+encKey, "TOKEN_ENCRYPTION_KEY="+encKey)
		updated = true
	} else {
		_ = os.Setenv("SESSION_ENCRYPTION_KEY", encKey)
	}

	ensureKey("GATEWAY_SHARED_SECRET")
	ensureKey("ADMIN_DASHBOARD_SECRET")

	if updated {
		out := strings.Join(lines, "\n")
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		if err := os.WriteFile(envPath, []byte(out), 0600); err != nil {
			log.Printf("[Do-it Setup] Generated in-memory session secrets (could not write .env: %v)", err)
		} else {
			log.Println("[Do-it Setup] Auto-generated missing encryption/gateway keys into .env")
		}
	}
}

func detectLocalLANIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil || ipNet.IP.IsLoopback() {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil {
				continue
			}
			if v4.IsPrivate() {
				return v4.String()
			}
		}
	}
	return "127.0.0.1"
}

func isPrivateOrLoopbackIP(ipStr string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func registerSetupRoutes(
	mux *http.ServeMux,
	cfg *config.Config,
	userStore *store.Store,
	botSession *session.DefaultBotSession,
) {
	isAuthorizedSetup := func(r *http.Request) bool {
		hasCF := r.Header.Get("CF-Connecting-IP") != "" || r.Header.Get("CF-Ray") != ""
		if !hasCF {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				host = r.RemoteAddr
			}
			if isPrivateOrLoopbackIP(host) {
				return true
			}
		}
		provided := strings.TrimSpace(r.URL.Query().Get("secret"))
		if provided == "" {
			provided = strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		}
		if provided == "" || cfg == nil {
			return false
		}
		if cfg.AdminDashboardSecret != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(cfg.AdminDashboardSecret)) == 1 {
			return true
		}
		if cfg.GatewaySharedSecret != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(cfg.GatewaySharedSecret)) == 1 {
			return true
		}
		return false
	}

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if isAuthorizedSetup(r) {
			http.Redirect(w, r, "/setup", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"service": "do-it", "status": "ok"})
	})

	mux.HandleFunc("GET /setup/status", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorizedSetup(r) {
			http.Error(w, "Forbidden: /setup is only accessible on localhost/LAN or with admin secret", http.StatusForbidden)
			return
		}
		var snap session.PairingSnapshot
		if botSession != nil {
			snap = botSession.GetPairingSnapshot()
		}
		port := 5122
		if cfg != nil && cfg.PortRelay > 0 {
			port = cfg.PortRelay
		}
		lanURL := fmt.Sprintf("http://%s:%d", detectLocalLANIP(), port)
		baseURL := lanURL
		if cfg != nil && strings.TrimSpace(cfg.BaseURL) != "" && !strings.HasPrefix(cfg.BaseURL, "http://127.0.0.1") {
			baseURL = cfg.BaseURL
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"whatsapp": snap,
			"lan_url":  lanURL,
			"base_url": baseURL,
			"has_llm":  cfg != nil && strings.TrimSpace(cfg.MetaAPIKey) != "",
		})
	})

	mux.HandleFunc("POST /setup/pair-phone", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorizedSetup(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if botSession == nil {
			http.Error(w, `{"error":"WhatsApp session unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Phone string `json:"phone"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
			return
		}
		code, err := botSession.RequestPhonePairingCode(r.Context(), req.Phone)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":  code,
			"phone": store.NormalizePhone(req.Phone),
		})
	})

	mux.HandleFunc("POST /setup/app-code", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorizedSetup(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if userStore == nil {
			http.Error(w, `{"error":"User store unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Phone string `json:"phone"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
		phone := store.NormalizePhone(req.Phone)
		if phone == "" && botSession != nil {
			phone = store.NormalizePhone(botSession.GetAdminPhone())
			if phone == "" {
				phone = store.NormalizePhone(botSession.GetBotPhone())
			}
		}
		if len(phone) < 10 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Enter your phone number with country code (e.g. 919876543210)"})
			return
		}
		if err := userStore.BootstrapAdminUser(r.Context(), phone); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		if botSession != nil && botSession.GetAdminPhone() == "" {
			botSession.SetAdminPhone(phone)
		}
		code, err := userStore.CreateMobilePairingCode(r.Context(), phone)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":  code,
			"phone": phone,
		})
	})

	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthorizedSetup(r) {
			http.Error(w, "Forbidden: /setup is only accessible on localhost/LAN or with ?secret=<ADMIN_DASHBOARD_SECRET>", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, setupPageHTML, duitLogoBase64)
	})
}

const setupPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Do-it · Easy Setup & Pairing</title>
  <style>
    :root { --bg:#07080b; --card:#101218; --border:rgba(255,255,255,0.09); --text:#f3f4f6; --muted:#9ca3af; --orange:#ff9500; --green:#22c55e; }
    * { box-sizing: border-box; }
    body { margin:0; font-family: system-ui, -apple-system, Segoe UI, Roboto, sans-serif; background:var(--bg); color:var(--text); padding:28px 16px; }
    .wrap { max-width: 720px; margin: 0 auto; display:flex; flex-direction:column; gap:18px; }
    .header { display:flex; align-items:center; justify-content:space-between; gap:14px; }
    .brand { display:flex; align-items:center; gap:12px; }
    .brand img { height:38px; width:auto; }
    .pill { font-size:12px; font-weight:600; padding:6px 12px; border-radius:999px; background:rgba(255,149,0,0.14); color:var(--orange); border:1px solid rgba(255,149,0,0.35); }
    .pill.ok { background:rgba(34,197,94,0.14); color:var(--green); border-color:rgba(34,197,94,0.35); }
    .card { background:var(--card); border:1px solid var(--border); border-radius:18px; padding:22px; }
    h2 { margin:0 0 6px; font-size:1.15rem; }
    p { margin:0 0 14px; color:var(--muted); font-size:0.92rem; line-height:1.5; }
    .row { display:flex; gap:10px; flex-wrap:wrap; }
    input { flex:1; min-width:210px; padding:12px 14px; border-radius:12px; border:1px solid var(--border); background:#08090d; color:#fff; font-size:0.95rem; }
    button { padding:12px 18px; border:0; border-radius:12px; background:var(--orange); color:#190c00; font-weight:700; font-size:0.94rem; cursor:pointer; }
    button.green { background:var(--green); color:#041f0e; }
    .code-box { margin-top:14px; padding:16px; border-radius:12px; background:#090b10; border:1px dashed rgba(255,149,0,0.45); display:none; }
    .code-val { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size:1.75rem; font-weight:800; letter-spacing:3px; color:#ffb340; }
    .hint { font-size:0.84rem; color:var(--muted); margin-top:8px; }
    .err { color:#f87171; font-size:0.88rem; margin-top:10px; display:none; }
    code { background:#181b24; padding:2px 6px; border-radius:6px; color:#e5e7eb; }
  </style>
</head>
<body>
  <div class="wrap">
    <div class="header">
      <div class="brand">
        <img src="data:image/png;base64,%s" alt="Do-it" />
        <span style="color:var(--muted);font-weight:600">Setup &amp; Pairing</span>
      </div>
      <span id="wa-pill" class="pill">Checking status...</span>
    </div>

    <div class="card">
      <h2>1. Pair the Android App (Zero WhatsApp Setup Needed)</h2>
      <p>Just want the mobile app + local AI agent right now? Enter your phone number (with country code) to bootstrap your owner account and generate a 1-time <code>XXXX-XXXX</code> app code.</p>
      <div class="row">
        <input id="app-phone" type="tel" placeholder="e.g. 919876543210" />
        <button class="green" onclick="genAppCode()">Generate App Code</button>
      </div>
      <div id="app-code-box" class="code-box">
        <div class="code-val" id="app-code-val"></div>
        <div class="hint">In the Android app: paste this code into <b>Pairing Code</b>, enter the same phone number, and under <b>Custom server</b> set <code id="lan-url"></code></div>
      </div>
      <div id="app-err" class="err"></div>
    </div>

    <div class="card">
      <h2>2. Link a WhatsApp Number (8-Digit Code, No QR Camera Needed)</h2>
      <p>Want Do-it on WhatsApp too? Enter the WhatsApp number you want to act as your agent (a spare SIM or WhatsApp Business number works best so it doesn't loop with your own chats).</p>
      <div class="row">
        <input id="wa-phone" type="tel" placeholder="Agent WhatsApp number e.g. 919876543210" />
        <button onclick="pairWhatsApp()">Get 8-Digit Code</button>
      </div>
      <div id="wa-code-box" class="code-box">
        <div class="code-val" id="wa-code-val"></div>
        <div class="hint">On that phone: open <b>WhatsApp &rarr; Settings &rarr; Linked Devices &rarr; Link a Device &rarr; Link with phone number instead</b> and enter the code above.</div>
      </div>
      <div id="wa-err" class="err"></div>
    </div>

    <div class="card" style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:10px">
      <div>
        <div style="font-weight:600">LLM Key &amp; Dashboard</div>
        <div id="llm-status" style="color:var(--muted);font-size:0.86rem">Checking .env status...</div>
      </div>
      <a href="/admin" style="color:var(--orange);text-decoration:none;font-weight:600">Open Admin Dashboard &rarr;</a>
    </div>
  </div>

  <script>
    const qSecret = new URLSearchParams(location.search).get('secret');
    const authSuffix = qSecret ? ('?secret=' + encodeURIComponent(qSecret)) : '';

    async function refreshStatus() {
      try {
        const res = await fetch('/setup/status' + authSuffix);
        if (!res.ok) return;
        const data = await res.json();
        document.getElementById('lan-url').textContent = data.lan_url || location.origin;
        const pill = document.getElementById('wa-pill');
        if (data.whatsapp && data.whatsapp.paired) {
          pill.textContent = 'WhatsApp Paired (' + data.whatsapp.bot_phone + ')';
          pill.className = 'pill ok';
        } else {
          pill.textContent = 'WhatsApp Not Paired (Optional)';
          pill.className = 'pill';
        }
        if (data.whatsapp && data.whatsapp.admin_phone && !document.getElementById('app-phone').value) {
          document.getElementById('app-phone').value = data.whatsapp.admin_phone;
        }
        document.getElementById('llm-status').textContent = data.has_llm
          ? 'Model API key detected in .env — ready to chat!'
          : 'No META_MODEL_API_KEY in .env yet — add your key in .env and restart.';
      } catch (_) {}
    }

    async function genAppCode() {
      const errEl = document.getElementById('app-err');
      errEl.style.display = 'none';
      const phone = document.getElementById('app-phone').value.trim();
      const res = await fetch('/setup/app-code' + authSuffix, {
        method: 'POST', headers: {'Content-Type':'application/json'},
        body: JSON.stringify({phone})
      });
      const data = await res.json();
      if (!res.ok) {
        errEl.textContent = data.error || 'Failed to generate code';
        errEl.style.display = 'block';
        return;
      }
      document.getElementById('app-code-val').textContent = data.code;
      document.getElementById('app-code-box').style.display = 'block';
    }

    async function pairWhatsApp() {
      const errEl = document.getElementById('wa-err');
      errEl.style.display = 'none';
      const phone = document.getElementById('wa-phone').value.trim();
      const res = await fetch('/setup/pair-phone' + authSuffix, {
        method: 'POST', headers: {'Content-Type':'application/json'},
        body: JSON.stringify({phone})
      });
      const data = await res.json();
      if (!res.ok) {
        errEl.textContent = data.error || 'Failed to request pairing code';
        errEl.style.display = 'block';
        return;
      }
      document.getElementById('wa-code-val').textContent = data.code;
      document.getElementById('wa-code-box').style.display = 'block';
    }

    refreshStatus();
    setInterval(refreshStatus, 3000);
  </script>
</body>
</html>`
