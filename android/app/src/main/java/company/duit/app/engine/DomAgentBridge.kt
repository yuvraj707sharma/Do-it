package company.duit.app.engine

import android.graphics.Bitmap
import android.graphics.Canvas
import android.util.Base64
import android.webkit.WebView
import company.duit.app.data.DomElementItem
import company.duit.app.data.DomSnapshot
import company.duit.app.data.WebAgentDecision
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import org.json.JSONArray
import org.json.JSONObject
import java.io.ByteArrayOutputStream
import kotlin.coroutines.resume

/**
 * Production on-device JS DOM + Set-of-Marks Pixel Eyes bridge for Android WebView.
 * Runs DOM extraction and action dispatch locally on-device to minimize tokens and battery.
 */
object DomAgentBridge {

    private const val DISTILL_DOM_JS = """
        (function() {
          try {
            var old = document.querySelectorAll('[data-duit-id]');
            for (var k = 0; k < old.length; k++) old[k].removeAttribute('data-duit-id');

            var vw = window.innerWidth || 360;
            var vh = window.innerHeight || 640;

            function isVisible(el) {
              if (!el || !el.getBoundingClientRect) return false;
              var st = window.getComputedStyle(el);
              if (!st || st.display === 'none' || st.visibility === 'hidden' || parseFloat(st.opacity || '1') === 0) return false;
              var r = el.getBoundingClientRect();
              if (r.width < 4 || r.height < 4) return false;
              if (r.bottom < -120 || r.top > vh + 240) return false;
              return true;
            }

            function isSensitiveEl(el) {
              if (!el) return false;
              var type = (el.getAttribute('type') || '').toLowerCase();
              if (type === 'password') return true;
              var ac = (el.getAttribute('autocomplete') || '').toLowerCase();
              if (ac === 'current-password' || ac === 'new-password' || ac === 'one-time-code' || ac === 'cc-number' || ac === 'cc-csc') return true;
              var meta = (
                (el.getAttribute('aria-label') || '') + ' ' +
                (el.placeholder || '') + ' ' +
                (el.name || '') + ' ' +
                (el.id || '') + ' ' +
                (el.className || '')
              ).toLowerCase();
              return /(password|passcode|\botp\b|\bpin\b|one-time-code|cvv|cvc|card number|secret|token)/.test(meta);
            }

            function labelFor(el) {
              var aria = el.getAttribute('aria-label') || el.getAttribute('title') || '';
              if (aria.trim()) return aria.trim().slice(0, 64);
              if (el.placeholder && el.placeholder.trim()) return el.placeholder.trim().slice(0, 64);
              if (el.id) {
                var lbl = document.querySelector('label[for="' + el.id.replace(/"/g, '\\"') + '"]');
                if (lbl && lbl.innerText && lbl.innerText.trim()) return lbl.innerText.trim().slice(0, 64);
              }
              var fallbackVal = isSensitiveEl(el) ? '' : (el.value || '');
              var txt = (el.innerText || fallbackVal || el.getAttribute('alt') || '').replace(/\s+/g, ' ').trim();
              return txt.slice(0, 64);
            }

            var selectors = 'a[href],button,input,select,textarea,[role="button"],[role="link"],[role="tab"],[role="menuitem"],[onclick]';
            var rawNodes = document.querySelectorAll(selectors);
            var elements = [];
            var hazardsMap = {};

            for (var i = 0; i < rawNodes.length && elements.length < 80; i++) {
              var el = rawNodes[i];
              if (!isVisible(el)) continue;
              var tag = (el.tagName || '').toLowerCase();
              var type = (el.getAttribute('type') || '').toLowerCase();
              if (type === 'hidden') continue;
              var role = (el.getAttribute('role') || '').toLowerCase();
              var lbl = labelFor(el);
              var lower = (lbl + ' ' + (el.name || '') + ' ' + (el.id || '') + ' ' + (el.className || '')).toLowerCase();

              var sensitive = isSensitiveEl(el);
              if (type === 'password') hazardsMap['login_password'] = true;
              if (lower.indexOf('captcha') >= 0 || lower.indexOf('recaptcha') >= 0 || lower.indexOf('hcaptcha') >= 0 || lower.indexOf('turnstile') >= 0) {
                hazardsMap['captcha'] = true;
              }
              if ((el.getAttribute('autocomplete') || '').toLowerCase() === 'one-time-code' || /\botp\b/.test(lower)) {
                hazardsMap['otp'] = true;
              }
              if ((tag === 'button' || type === 'submit' || role === 'button') &&
                  /(pay now|place order|complete purchase|confirm payment|make payment|proceed to pay|book & pay)/.test(lower)) {
                hazardsMap['payment_submit'] = true;
              }

              var idNum = elements.length + 1;
              el.setAttribute('data-duit-id', String(idNum));
              var rect = el.getBoundingClientRect();
              var val = '';
              if (sensitive || lower.indexOf('cvv') >= 0 || lower.indexOf('card number') >= 0) {
                val = el.value ? '[REDACTED]' : '';
              } else if (tag === 'input' || tag === 'textarea' || tag === 'select') {
                val = String(el.value || '').slice(0, 64);
              }
              elements.push({
                id: idNum,
                tag: tag,
                type: type,
                role: role,
                label: lbl,
                value: val,
                x: Math.round(rect.left),
                y: Math.round(rect.top),
                w: Math.round(rect.width),
                h: Math.round(rect.height),
                disabled: !!el.disabled,
                checked: !!el.checked
              });
            }

            // Detect embedded CAPTCHA iframes or containers even without matching inputs
            var captchaNodes = document.querySelectorAll('.g-recaptcha,.h-captcha,.cf-turnstile,iframe[src*="recaptcha"],iframe[src*="hcaptcha"],iframe[src*="turnstile"]');
            for (var c = 0; c < captchaNodes.length; c++) {
              if (isVisible(captchaNodes[c])) hazardsMap['captcha'] = true;
            }

            var bodyText = (document.body && document.body.innerText ? document.body.innerText : '')
              .replace(/\s+/g, ' ').trim();
            var lowBody = bodyText.slice(0, 1500).toLowerCase();
            if (lowBody.indexOf('verify you are human') >= 0 || lowBody.indexOf('complete the captcha') >= 0) {
              hazardsMap['captcha'] = true;
            }

            return JSON.stringify({
              url: window.location.href || '',
              title: document.title || '',
              page_text: bodyText.slice(0, 2200),
              elements: elements,
              hazards: Object.keys(hazardsMap)
            });
          } catch (e) {
            return JSON.stringify({ error: String(e), url: window.location.href || '', title: document.title || '', page_text: '', elements: [], hazards: [] });
          }
        })();
    """

    suspend fun distillDomSnapshot(webView: WebView): Result<DomSnapshot> =
        withContext(Dispatchers.Main) {
            runCatching {
                val raw = evaluateJsString(webView, DISTILL_DOM_JS)
                val obj = JSONObject(raw)
                val err = obj.optString("error")
                if (err.isNotBlank()) throw IllegalStateException("DOM read error: $err")
                parseSnapshotJson(obj)
            }
        }

    private val sensitiveFieldPattern = Regex(
        """(password|passcode|\botp\b|\bpin\b|one-time-code|cvv|cvc|card number|secret|token)""",
        RegexOption.IGNORE_CASE
    )

    fun isSensitiveElement(el: DomElementItem): Boolean {
        val t = el.type.trim().lowercase()
        if (t == "password") return true
        return sensitiveFieldPattern.containsMatchIn("${el.label} ${el.role}")
    }

    /**
     * Strips any accidental secret/password/OTP/card values before uploading DOM snapshots
     * to the backend `/api/mobile/web/step` planner.
     */
    fun sanitizeSnapshot(snapshot: DomSnapshot): DomSnapshot {
        val cleanElements = snapshot.elements.map { el ->
            if (isSensitiveElement(el)) {
                val safeVal = if (el.value.isNotBlank()) "[REDACTED]" else ""
                val safeLabel = if (el.value.isNotBlank() && el.label == el.value) "[REDACTED]" else el.label
                el.copy(label = safeLabel, value = safeVal)
            } else {
                el
            }
        }
        return snapshot.copy(elements = cleanElements)
    }

    fun parseSnapshotJson(obj: JSONObject): DomSnapshot {
        val els = mutableListOf<DomElementItem>()
        val arr = obj.optJSONArray("elements") ?: JSONArray()
        for (i in 0 until arr.length()) {
            val e = arr.optJSONObject(i) ?: continue
            els.add(
                DomElementItem(
                    id = e.optInt("id", i + 1),
                    tag = e.optString("tag"),
                    type = e.optString("type"),
                    role = e.optString("role"),
                    label = e.optString("label"),
                    value = e.optString("value"),
                    x = e.optInt("x"),
                    y = e.optInt("y"),
                    w = e.optInt("w"),
                    h = e.optInt("h"),
                    disabled = e.optBoolean("disabled", false),
                    checked = e.optBoolean("checked", false)
                )
            )
        }
        val hazards = mutableListOf<String>()
        val hArr = obj.optJSONArray("hazards") ?: JSONArray()
        for (i in 0 until hArr.length()) {
            val s = hArr.optString(i)
            if (s.isNotBlank()) hazards.add(s)
        }
        return sanitizeSnapshot(
            DomSnapshot(
                url = obj.optString("url"),
                title = obj.optString("title"),
                pageText = obj.optString("page_text"),
                elements = els,
                hazards = hazards
            )
        )
    }

    /**
     * Builds the JSON request body sent to `/api/mobile/web/step`, always scrubbing sensitive
     * password/OTP/card inputs before serialization.
     */
    fun buildWebStepPayload(
        goal: String,
        step: Int,
        snapshot: DomSnapshot,
        history: List<String>,
        screenshotB64: String? = null
    ): JSONObject {
        val safeSnapshot = sanitizeSnapshot(snapshot)
        val elArr = JSONArray().apply {
            for (el in safeSnapshot.elements) {
                put(
                    JSONObject()
                        .put("id", el.id)
                        .put("tag", el.tag)
                        .put("type", el.type)
                        .put("role", el.role)
                        .put("label", el.label)
                        .put("value", el.value)
                        .put("x", el.x)
                        .put("y", el.y)
                        .put("w", el.w)
                        .put("h", el.h)
                        .put("disabled", el.disabled)
                        .put("checked", el.checked)
                )
            }
        }
        val payload = JSONObject()
            .put("goal", goal)
            .put("step", step)
            .put("url", safeSnapshot.url)
            .put("title", safeSnapshot.title)
            .put("page_text", safeSnapshot.pageText)
            .put("elements", elArr)
            .put("hazards", JSONArray(safeSnapshot.hazards))
            .put("history", JSONArray(history))
        if (!screenshotB64.isNullOrBlank()) {
            payload.put("screenshot_b64", screenshotB64)
        }
        return payload
    }

    suspend fun setSetOfMarksOverlay(webView: WebView, visible: Boolean) {
        withContext(Dispatchers.Main) {
            val js = if (!visible) {
                """(function(){ var r=document.getElementById('duit-som-overlay'); if(r) r.remove(); return 'off'; })();"""
            } else {
                """
                (function(){
                  var prev=document.getElementById('duit-som-overlay');
                  if(prev) prev.remove();
                  var wrap=document.createElement('div');
                  wrap.id='duit-som-overlay';
                  wrap.style.cssText='position:fixed;inset:0;pointer-events:none;z-index:2147483647;';
                  var els=document.querySelectorAll('[data-duit-id]');
                  for(var i=0;i<els.length;i++){
                    var el=els[i];
                    var r=el.getBoundingClientRect();
                    if(r.width<4||r.height<4||r.bottom<0||r.top>window.innerHeight) continue;
                    var box=document.createElement('div');
                    box.textContent=el.getAttribute('data-duit-id');
                    box.style.cssText='position:fixed;left:'+Math.max(2,Math.round(r.left))+'px;top:'+Math.max(2,Math.round(r.top))+'px;background:#1ECA60;color:#000;font:bold 11px/1 monospace;padding:2px 4px;border-radius:4px;border:1px solid #000;box-shadow:0 1px 4px rgba(0,0,0,0.6);';
                    wrap.appendChild(box);
                  }
                  document.documentElement.appendChild(wrap);
                  return 'on';
                })();
                """.trimIndent()
            }
            runCatching { evaluateJsString(webView, js) }
        }
    }

    suspend fun captureCompressedViewportJpeg(webView: WebView, maxWidth: Int = 720, quality: Int = 62): String? =
        withContext(Dispatchers.Main) {
            runCatching {
                val w = webView.width
                val h = webView.height
                if (w <= 0 || h <= 0) return@runCatching null
                val scale = (maxWidth.toFloat() / w.toFloat()).coerceAtMost(1.0f)
                val tw = (w * scale).toInt().coerceAtLeast(1)
                val th = (h * scale).toInt().coerceAtLeast(1)
                val bmp = Bitmap.createBitmap(tw, th, Bitmap.Config.RGB_565)
                val canvas = Canvas(bmp)
                canvas.scale(scale, scale)
                webView.draw(canvas)
                val out = ByteArrayOutputStream()
                bmp.compress(Bitmap.CompressFormat.JPEG, quality, out)
                bmp.recycle()
                Base64.encodeToString(out.toByteArray(), Base64.NO_WRAP)
            }.getOrNull()
        }

    suspend fun executeDecision(webView: WebView, decision: WebAgentDecision): Result<String> =
        withContext(Dispatchers.Main) {
            runCatching {
                val js = buildExecuteActionJs(decision)
                evaluateJsString(webView, js)
            }
        }

    fun buildExecuteActionJs(decision: WebAgentDecision): String {
        val actionJson = JSONObject.quote(decision.action)
        val textJson = JSONObject.quote(decision.text)
        val dirJson = JSONObject.quote(decision.direction)
        val id = decision.elementId
        val submitFlag = if (decision.submit) "true" else "false"

        return """
            (function() {
              var act = $actionJson;
              if (act === 'scroll') {
                var dir = $dirJson;
                if (dir === 'top') { window.scrollTo({top:0, behavior:'smooth'}); return 'scrolled top'; }
                var delta = Math.round((window.innerHeight || 600) * 0.72) * (dir === 'up' ? -1 : 1);
                window.scrollBy({top: delta, behavior:'smooth'});
                return 'scrolled ' + dir;
              }
              var el = document.querySelector('[data-duit-id="$id"]');
              if (!el) return 'ERR:element_not_found';
              el.scrollIntoView({block:'center', behavior:'smooth'});
              var oldOutline = el.style.outline;
              el.style.outline = '2px solid #1ECA60';
              setTimeout(function(){ try { el.style.outline = oldOutline; } catch(_){} }, 850);

              if (act === 'click') {
                el.focus();
                ['pointerdown','mousedown','mouseup','click'].forEach(function(ev){
                  el.dispatchEvent(new MouseEvent(ev, {bubbles:true, cancelable:true, view:window}));
                });
                return 'clicked #' + $id;
              }

              if (act === 'type') {
                el.focus();
                var proto = el.tagName === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype;
                var desc = Object.getOwnPropertyDescriptor(proto, 'value');
                if (desc && desc.set) desc.set.call(el, $textJson); else el.value = $textJson;
                el.dispatchEvent(new Event('input', {bubbles:true}));
                el.dispatchEvent(new Event('change', {bubbles:true}));
                if ($submitFlag) {
                  if (el.form && el.form.requestSubmit) el.form.requestSubmit();
                  else if (el.form) el.form.submit();
                  else el.dispatchEvent(new KeyboardEvent('keydown', {key:'Enter', code:'Enter', keyCode:13, which:13, bubbles:true}));
                }
                return 'typed into #' + $id;
              }

              if (act === 'select') {
                var wanted = $textJson.toLowerCase();
                var matched = false;
                if (el.options) {
                  for (var i=0; i<el.options.length; i++) {
                    var opt = el.options[i];
                    if ((opt.value||'').toLowerCase() === wanted || (opt.text||'').trim().toLowerCase().indexOf(wanted) >= 0) {
                      el.selectedIndex = i;
                      matched = true;
                      break;
                    }
                  }
                }
                el.dispatchEvent(new Event('change', {bubbles:true}));
                return matched ? ('selected #' + $id) : ('select_fallback #' + $id);
              }
              return 'noop';
            })();
        """.trimIndent()
    }

    private suspend fun evaluateJsString(webView: WebView, script: String): String =
        suspendCancellableCoroutine { cont ->
            webView.evaluateJavascript(script) { raw ->
                if (!cont.isActive) return@evaluateJavascript
                val decoded = runCatching {
                    if (raw == null || raw == "null") ""
                    else JSONObject("{\"v\":$raw}").optString("v")
                }.getOrElse { raw ?: "" }
                cont.resume(decoded)
            }
        }
}
