package company.duit.app.ui

import android.annotation.SuppressLint
import android.content.Intent
import android.graphics.Color as AndroidColor
import android.os.Bundle
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.AutoAwesome
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.KeyboardArrowDown
import androidx.compose.material.icons.rounded.KeyboardArrowUp
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Stop
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.VisibilityOff
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import company.duit.app.data.DuitApiClient
import company.duit.app.data.SessionPrefs
import company.duit.app.engine.DomAgentBridge
import company.duit.app.engine.LocalWebEngine
import company.duit.app.ui.theme.DuitAmber
import company.duit.app.ui.theme.DuitCard
import company.duit.app.ui.theme.DuitDanger
import company.duit.app.ui.theme.DuitEmerald
import company.duit.app.ui.theme.DuitEmeraldSoft
import company.duit.app.ui.theme.DuitHairline
import company.duit.app.ui.theme.DuitHairlineStrong
import company.duit.app.ui.theme.DuitMidnight
import company.duit.app.ui.theme.DuitSky
import company.duit.app.ui.theme.DuitSurface
import company.duit.app.ui.theme.DuitSurfaceElevated
import company.duit.app.ui.theme.DuitTextMuted
import company.duit.app.ui.theme.DuitTextPrimary
import company.duit.app.ui.theme.DuitTheme
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

/**
 * Interactive in-app Chromium WebView with on-device JS DOM + Set-of-Marks Pixel Eyes agent.
 * Executes DOM reads & actions locally on the user's phone with automatic HITL pauses for
 * logins, OTPs, CAPTCHAs, and payments.
 */
class PortalWebViewActivity : ComponentActivity() {
    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge(
            statusBarStyle = SystemBarStyle.dark(AndroidColor.TRANSPARENT),
            navigationBarStyle = SystemBarStyle.dark(AndroidColor.TRANSPARENT)
        )
        super.onCreate(savedInstanceState)

        val initialRawUrl = intent.getStringExtra(EXTRA_URL).orEmpty().ifBlank { "https://duckduckgo.com" }
        val initialSafeUrl = runCatching { LocalWebEngine.normalizePublicUrl(initialRawUrl) }
            .getOrElse { "https://duckduckgo.com" }
        val initialGoal = intent.getStringExtra(EXTRA_GOAL).orEmpty()

        val prefs = SessionPrefs(applicationContext)
        val api = DuitApiClient()

        setContent {
            DuitTheme {
                val scope = rememberCoroutineScope()
                val haptics = LocalHapticFeedback.current
                val clipboard = LocalClipboardManager.current

                var webViewRef by remember { mutableStateOf<WebView?>(null) }
                var urlDraft by remember { mutableStateOf(initialSafeUrl) }
                var loading by remember { mutableStateOf(true) }

                var coPilotExpanded by remember { mutableStateOf(true) }
                var goalDraft by remember { mutableStateOf(initialGoal) }
                var pixelEyesEnabled by remember { mutableStateOf(false) }

                var agentRunning by remember { mutableStateOf(false) }
                var agentJob by remember { mutableStateOf<Job?>(null) }
                var currentStep by remember { mutableIntStateOf(0) }
                var activeModeBadge by remember { mutableStateOf("Auto") }
                var statusMessage by remember { mutableStateOf("Ready to assist on this page") }
                var pauseReason by remember { mutableStateOf<String?>(null) }
                var doneSummary by remember { mutableStateOf<String?>(null) }
                var errorMessage by remember { mutableStateOf<String?>(null) }
                var copiedSummary by remember { mutableStateOf(false) }

                fun navigateToUrl(raw: String) {
                    val safe = runCatching { LocalWebEngine.normalizePublicUrl(raw) }.getOrNull()
                    if (safe == null) {
                        errorMessage = "Enter a valid http/https URL"
                        return
                    }
                    errorMessage = null
                    urlDraft = safe
                    loading = true
                    webViewRef?.loadUrl(safe)
                }

                fun stopAgent(reason: String = "Stopped") {
                    agentJob?.cancel()
                    agentJob = null
                    agentRunning = false
                    statusMessage = reason
                    scope.launch {
                        webViewRef?.let { DomAgentBridge.setSetOfMarksOverlay(it, pixelEyesEnabled) }
                    }
                }

                fun runAgent() {
                    val goal = goalDraft.trim()
                    if (goal.isEmpty()) {
                        errorMessage = "Enter what DUIT should do on this page"
                        return
                    }
                    val session = prefs.load()
                    if (session == null) {
                        errorMessage = "Sign in to DUIT first to continue"
                        return
                    }
                    val wv = webViewRef ?: return

                    agentJob?.cancel()
                    pauseReason = null
                    doneSummary = null
                    errorMessage = null
                    agentRunning = true
                    currentStep = 0
                    haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)

                    agentJob = scope.launch {
                        val history = mutableListOf<String>()
                        try {
                            for (stepIdx in 0 until 12) {
                                currentStep = stepIdx + 1
                                statusMessage = "Reading page DOM..."

                                var waitMs = 0
                                while (loading && waitMs < 4000) {
                                    delay(150)
                                    waitMs += 150
                                }
                                delay(220)

                                val snapResult = DomAgentBridge.distillDomSnapshot(wv)
                                val snap = snapResult.getOrElse {
                                    errorMessage = it.message ?: "Failed to read page"
                                    stopAgent("Error reading page")
                                    return@launch
                                }

                                if (snap.hazards.isNotEmpty()) {
                                    val hMsg = when {
                                        "captcha" in snap.hazards -> "CAPTCHA detected — solve it directly on screen, then tap Resume."
                                        "otp" in snap.hazards -> "OTP verification detected — enter code on screen, then tap Resume."
                                        "login_password" in snap.hazards -> "Password login required — sign in directly, then tap Resume."
                                        else -> "Checkout / payment button detected — review and confirm directly."
                                    }
                                    pauseReason = hMsg
                                    activeModeBadge = "Your Turn"
                                    stopAgent("Paused for your action")
                                    return@launch
                                }

                                var shotB64: String? = null
                                if (pixelEyesEnabled) {
                                    activeModeBadge = "Visual"
                                    DomAgentBridge.setSetOfMarksOverlay(wv, true)
                                    delay(60)
                                    shotB64 = DomAgentBridge.captureCompressedViewportJpeg(wv)
                                    DomAgentBridge.setSetOfMarksOverlay(wv, true)
                                } else {
                                    activeModeBadge = "Auto"
                                }

                                statusMessage = if (shotB64 != null) "Inspecting layout..." else "Reading page..."
                                var decRes = api.planWebAgentStep(
                                    baseUrl = session.baseUrl,
                                    token = session.token,
                                    goal = goal,
                                    step = stepIdx,
                                    snapshot = snap,
                                    history = history,
                                    screenshotB64 = shotB64
                                )
                                var dec = decRes.getOrElse {
                                    errorMessage = it.message ?: "Request failed"
                                    stopAgent("Paused on error")
                                    return@launch
                                }

                                // Auto-upgrade single step to visual inspection if labels weren't enough
                                if (dec.action == "request_vision" && shotB64 == null) {
                                    activeModeBadge = "Visual"
                                    statusMessage = "Inspecting visual layout..."
                                    DomAgentBridge.setSetOfMarksOverlay(wv, true)
                                    delay(80)
                                    val fallbackShot = DomAgentBridge.captureCompressedViewportJpeg(wv)
                                    if (!pixelEyesEnabled) {
                                        DomAgentBridge.setSetOfMarksOverlay(wv, false)
                                    }
                                    decRes = api.planWebAgentStep(
                                        baseUrl = session.baseUrl,
                                        token = session.token,
                                        goal = goal,
                                        step = stepIdx,
                                        snapshot = snap,
                                        history = history,
                                        screenshotB64 = fallbackShot
                                    )
                                    dec = decRes.getOrElse {
                                        errorMessage = it.message ?: "Vision fallback failed"
                                        stopAgent("Stopped on error")
                                        return@launch
                                    }
                                }

                                when (dec.action) {
                                    "done" -> {
                                        doneSummary = dec.summary.ifBlank { "Task completed." }
                                        stopAgent("Completed in ${stepIdx + 1} step(s)")
                                        haptics.performHapticFeedback(HapticFeedbackType.LongPress)
                                        return@launch
                                    }
                                    "pause_hitl" -> {
                                        pauseReason = dec.reason.ifBlank { "Paused — complete on screen, then tap Resume." }
                                        activeModeBadge = "Your Turn"
                                        stopAgent("Paused for your input")
                                        return@launch
                                    }
                                    "navigate" -> {
                                        val nextUrl = runCatching { LocalWebEngine.normalizePublicUrl(dec.url) }.getOrNull()
                                        if (nextUrl == null) {
                                            errorMessage = "Blocked unsafe redirect: ${dec.url}"
                                            stopAgent("Stopped")
                                            return@launch
                                        }
                                        statusMessage = dec.thought.ifBlank { "Opening $nextUrl" }
                                        history.add("Step ${stepIdx + 1}: navigated to $nextUrl")
                                        navigateToUrl(nextUrl)
                                        delay(900)
                                    }
                                    "click", "type", "select", "scroll" -> {
                                        statusMessage = dec.thought.ifBlank { "${dec.action} #${dec.elementId}" }
                                        val execOut = DomAgentBridge.executeDecision(wv, dec).getOrElse { "ERR:${it.message}" }
                                        history.add("Step ${stepIdx + 1}: $execOut (${dec.thought.take(40)})")
                                        delay(if (dec.action == "click" || dec.submit) 950L else 450L)
                                    }
                                    else -> {
                                        pauseReason = "Paused cleanly. Complete on screen or tap Resume."
                                        stopAgent("Paused")
                                        return@launch
                                    }
                                }
                            }
                            pauseReason = "Reached 12-step cycle limit. Tap Resume to continue."
                            stopAgent("Step limit reached")
                        } finally {
                            agentRunning = false
                        }
                    }
                }

                Column(
                    modifier = Modifier
                        .fillMaxSize()
                        .background(DuitMidnight)
                        .statusBarsPadding()
                        .navigationBarsPadding()
                        .imePadding()
                ) {
                    // Pitch-black top browser chrome
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .background(DuitMidnight)
                            .padding(horizontal = 8.dp, vertical = 8.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        IconButton(onClick = { finish() }, modifier = Modifier.size(36.dp)) {
                            Icon(
                                Icons.AutoMirrored.Rounded.ArrowBack,
                                contentDescription = "Back",
                                tint = DuitTextPrimary,
                                modifier = Modifier.size(20.dp)
                            )
                        }

                        Box(
                            modifier = Modifier
                                .weight(1f)
                                .clip(RoundedCornerShape(18.dp))
                                .background(DuitSurface)
                                .border(0.6.dp, DuitHairline, RoundedCornerShape(18.dp))
                                .padding(horizontal = 12.dp, vertical = 8.dp)
                        ) {
                            BasicTextField(
                                value = urlDraft,
                                onValueChange = { urlDraft = it },
                                singleLine = true,
                                textStyle = MaterialTheme.typography.bodySmall.copy(color = DuitTextPrimary),
                                cursorBrush = SolidColor(DuitEmerald),
                                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Go),
                                keyboardActions = KeyboardActions(onGo = { navigateToUrl(urlDraft) }),
                                modifier = Modifier.fillMaxWidth()
                            )
                        }

                        Spacer(modifier = Modifier.width(4.dp))

                        IconButton(
                            onClick = {
                                pixelEyesEnabled = !pixelEyesEnabled
                                haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                                scope.launch {
                                    webViewRef?.let {
                                        if (pixelEyesEnabled) DomAgentBridge.distillDomSnapshot(it)
                                        DomAgentBridge.setSetOfMarksOverlay(it, pixelEyesEnabled)
                                    }
                                }
                            },
                            modifier = Modifier.size(36.dp)
                        ) {
                            Icon(
                                imageVector = if (pixelEyesEnabled) Icons.Rounded.Visibility else Icons.Rounded.VisibilityOff,
                                contentDescription = "Toggle visual page inspection",
                                tint = if (pixelEyesEnabled) DuitEmerald else DuitTextMuted,
                                modifier = Modifier.size(19.dp)
                            )
                        }

                        IconButton(
                            onClick = {
                                loading = true
                                webViewRef?.reload()
                            },
                            modifier = Modifier.size(36.dp)
                        ) {
                            Icon(
                                Icons.Rounded.Refresh,
                                contentDescription = "Reload",
                                tint = DuitTextMuted,
                                modifier = Modifier.size(19.dp)
                            )
                        }
                    }

                    if (loading) {
                        LinearProgressIndicator(
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(2.dp),
                            color = DuitEmerald,
                            trackColor = DuitMidnight
                        )
                    } else {
                        HorizontalDivider(thickness = 0.5.dp, color = DuitHairline)
                    }

                    // Embedded Chromium WebView
                    AndroidView(
                        modifier = Modifier
                            .weight(1f)
                            .fillMaxWidth(),
                        factory = { ctx ->
                            WebView(ctx).apply {
                                webViewRef = this
                                settings.javaScriptEnabled = true
                                settings.domStorageEnabled = true
                                settings.useWideViewPort = true
                                settings.loadWithOverviewMode = true
                                settings.builtInZoomControls = true
                                settings.displayZoomControls = false
                                webViewClient = object : WebViewClient() {
                                    override fun shouldOverrideUrlLoading(
                                        view: WebView?,
                                        request: WebResourceRequest?
                                    ): Boolean {
                                        val scheme = request?.url?.scheme?.lowercase().orEmpty()
                                        return scheme != "http" && scheme != "https"
                                    }

                                    override fun onPageStarted(view: WebView?, url: String?, favicon: android.graphics.Bitmap?) {
                                        loading = true
                                        if (!url.isNullOrBlank()) urlDraft = url
                                    }

                                    override fun onPageFinished(view: WebView?, url: String?) {
                                        loading = false
                                        if (!url.isNullOrBlank()) urlDraft = url
                                        if (pixelEyesEnabled && view != null) {
                                            scope.launch {
                                                DomAgentBridge.distillDomSnapshot(view)
                                                DomAgentBridge.setSetOfMarksOverlay(view, true)
                                            }
                                        }
                                    }
                                }
                                loadUrl(initialSafeUrl)
                            }
                        }
                    )

                    // On-Device JS + Pixel Agent Co-Pilot Dock
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .background(DuitSurface)
                    ) {
                        HorizontalDivider(thickness = 0.6.dp, color = DuitHairlineStrong)

                        // Header bar
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable { coPilotExpanded = !coPilotExpanded }
                                .padding(horizontal = 14.dp, vertical = 10.dp),
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            Icon(
                                Icons.Rounded.AutoAwesome,
                                contentDescription = null,
                                tint = DuitEmerald,
                                modifier = Modifier.size(17.dp)
                            )
                            Spacer(modifier = Modifier.width(8.dp))
                            Text(
                                text = "DUIT Assist",
                                style = MaterialTheme.typography.labelLarge,
                                fontWeight = FontWeight.SemiBold,
                                color = DuitTextPrimary
                            )
                            Spacer(modifier = Modifier.width(8.dp))
                            Box(
                                modifier = Modifier
                                    .clip(RoundedCornerShape(8.dp))
                                    .background(if (pauseReason != null) DuitAmber.copy(alpha = 0.2f) else DuitEmeraldSoft)
                                    .padding(horizontal = 7.dp, vertical = 2.dp)
                            ) {
                                Text(
                                    text = if (currentStep > 0) "Step $currentStep • $activeModeBadge" else activeModeBadge,
                                    style = MaterialTheme.typography.labelSmall,
                                    color = if (pauseReason != null) DuitAmber else DuitEmerald
                                )
                            }
                            Spacer(modifier = Modifier.weight(1f))
                            Icon(
                                imageVector = if (coPilotExpanded) Icons.Rounded.KeyboardArrowDown else Icons.Rounded.KeyboardArrowUp,
                                contentDescription = null,
                                tint = DuitTextMuted,
                                modifier = Modifier.size(18.dp)
                            )
                        }

                        AnimatedVisibility(visible = coPilotExpanded) {
                            Column(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .padding(start = 14.dp, end = 14.dp, bottom = 12.dp),
                                verticalArrangement = Arrangement.spacedBy(8.dp)
                            ) {
                                Text(
                                    text = statusMessage,
                                    style = MaterialTheme.typography.bodySmall,
                                    color = if (agentRunning) DuitEmerald else DuitTextMuted,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis
                                )

                                if (!errorMessage.isNullOrBlank()) {
                                    Text(
                                        text = errorMessage.orEmpty(),
                                        style = MaterialTheme.typography.bodySmall,
                                        color = DuitDanger
                                    )
                                }

                                pauseReason?.let { pMsg ->
                                    Column(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .clip(RoundedCornerShape(14.dp))
                                            .background(DuitAmber.copy(alpha = 0.14f))
                                            .border(0.6.dp, DuitAmber.copy(alpha = 0.4f), RoundedCornerShape(14.dp))
                                            .padding(12.dp),
                                        verticalArrangement = Arrangement.spacedBy(8.dp)
                                    ) {
                                        Text(
                                            text = pMsg,
                                            style = MaterialTheme.typography.bodySmall,
                                            color = DuitTextPrimary
                                        )
                                        Button(
                                            onClick = { runAgent() },
                                            shape = RoundedCornerShape(16.dp),
                                            colors = ButtonDefaults.buttonColors(
                                                containerColor = DuitEmerald,
                                                contentColor = Color.Black
                                            ),
                                            contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp)
                                        ) {
                                            Text("Resume", style = MaterialTheme.typography.labelLarge)
                                        }
                                    }
                                }

                                doneSummary?.let { summary ->
                                    Column(
                                        modifier = Modifier
                                            .fillMaxWidth()
                                            .clip(RoundedCornerShape(14.dp))
                                            .background(DuitSurfaceElevated)
                                            .border(0.6.dp, DuitHairlineStrong, RoundedCornerShape(14.dp))
                                            .padding(12.dp),
                                        verticalArrangement = Arrangement.spacedBy(8.dp)
                                    ) {
                                        Text(
                                            text = summary,
                                            style = MaterialTheme.typography.bodySmall,
                                            color = DuitTextPrimary
                                        )
                                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                                            OutlinedButton(
                                                onClick = {
                                                    clipboard.setText(AnnotatedString(summary))
                                                    copiedSummary = true
                                                },
                                                shape = RoundedCornerShape(14.dp),
                                                contentPadding = PaddingValues(horizontal = 12.dp, vertical = 4.dp)
                                            ) {
                                                Icon(
                                                    imageVector = if (copiedSummary) Icons.Rounded.Check else Icons.Rounded.ContentCopy,
                                                    contentDescription = null,
                                                    modifier = Modifier.size(14.dp)
                                                )
                                                Spacer(modifier = Modifier.width(4.dp))
                                                Text(if (copiedSummary) "Copied" else "Copy")
                                            }
                                            Button(
                                                onClick = {
                                                    setResult(
                                                        RESULT_OK,
                                                        Intent().putExtra(EXTRA_RESULT_SUMMARY, summary)
                                                    )
                                                    finish()
                                                },
                                                shape = RoundedCornerShape(14.dp),
                                                colors = ButtonDefaults.buttonColors(
                                                    containerColor = DuitEmerald,
                                                    contentColor = Color.Black
                                                ),
                                                contentPadding = PaddingValues(horizontal = 12.dp, vertical = 4.dp)
                                            ) {
                                                Text("Send to Chat")
                                            }
                                        }
                                    }
                                }

                                // Goal pill + Play/Stop
                                Row(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .clip(RoundedCornerShape(22.dp))
                                        .background(DuitMidnight)
                                        .border(0.7.dp, DuitHairlineStrong, RoundedCornerShape(22.dp))
                                        .padding(start = 14.dp, end = 6.dp, top = 5.dp, bottom = 5.dp),
                                    verticalAlignment = Alignment.CenterVertically
                                ) {
                                    Box(
                                        modifier = Modifier
                                            .weight(1f)
                                            .padding(vertical = 6.dp),
                                        contentAlignment = Alignment.CenterStart
                                    ) {
                                        if (goalDraft.isEmpty()) {
                                            Text(
                                                text = "What should DUIT do on this page?",
                                                style = MaterialTheme.typography.bodySmall,
                                                color = DuitTextMuted
                                            )
                                        }
                                        BasicTextField(
                                            value = goalDraft,
                                            onValueChange = { goalDraft = it },
                                            textStyle = MaterialTheme.typography.bodyMedium.copy(color = DuitTextPrimary),
                                            cursorBrush = SolidColor(DuitEmerald),
                                            maxLines = 2,
                                            modifier = Modifier.fillMaxWidth()
                                        )
                                    }

                                    Spacer(modifier = Modifier.width(8.dp))

                                    Box(
                                        modifier = Modifier
                                            .size(34.dp)
                                            .clip(CircleShape)
                                            .background(if (agentRunning) DuitDanger else DuitEmerald)
                                            .clickable {
                                                if (agentRunning) stopAgent("Stopped by user") else runAgent()
                                            },
                                        contentAlignment = Alignment.Center
                                    ) {
                                        if (agentRunning) {
                                            Icon(
                                                Icons.Rounded.Stop,
                                                contentDescription = "Stop",
                                                tint = Color.White,
                                                modifier = Modifier.size(18.dp)
                                            )
                                        } else {
                                            Icon(
                                                Icons.Rounded.PlayArrow,
                                                contentDescription = "Run",
                                                tint = Color.Black,
                                                modifier = Modifier.size(19.dp)
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }

    companion object {
        const val EXTRA_URL = "extra_url"
        const val EXTRA_TITLE = "extra_title"
        const val EXTRA_GOAL = "extra_goal"
        const val EXTRA_RESULT_SUMMARY = "extra_result_summary"
    }
}
