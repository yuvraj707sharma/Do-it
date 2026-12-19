package company.duit.app

import android.Manifest
import android.content.Intent
import android.graphics.Color
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import company.duit.app.data.ChatSendPayload
import company.duit.app.data.ClientActionItem
import company.duit.app.data.DuitApiClient
import company.duit.app.data.SessionPrefs
import company.duit.app.data.StoredSession
import company.duit.app.data.TurnItem
import company.duit.app.engine.LocalWebEngine
import company.duit.app.notifications.AlarmScheduler
import company.duit.app.notifications.DuitNotificationHelper
import company.duit.app.notifications.NotificationSyncWorker
import company.duit.app.ui.DuitMainUiState
import company.duit.app.ui.LoginScreen
import company.duit.app.ui.MainScreen
import company.duit.app.ui.openOAuthCustomTab
import company.duit.app.ui.theme.DuitTheme
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    private val deepLinkPortal = mutableStateOf<ClientActionItem?>(null)

    private fun parsePortalIntent(intent: Intent?): ClientActionItem? {
        val data = intent?.data ?: return null
        if (data.scheme != "duit" || data.host != "portal") return null
        val targetUrl = data.getQueryParameter("url").orEmpty().trim()
        if (!targetUrl.startsWith("https://", ignoreCase = true)) return null
        val goal = data.getQueryParameter("goal").orEmpty().trim()
        return ClientActionItem(type = "open_web_portal", url = targetUrl, goal = goal)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        parsePortalIntent(intent)?.let { deepLinkPortal.value = it }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge(
            statusBarStyle = SystemBarStyle.dark(Color.TRANSPARENT),
            navigationBarStyle = SystemBarStyle.dark(Color.TRANSPARENT)
        )
        super.onCreate(savedInstanceState)
        parsePortalIntent(intent)?.let { deepLinkPortal.value = it }

        val prefs = SessionPrefs(applicationContext)
        val api = DuitApiClient()
        val localWeb = LocalWebEngine()

        val initialCachedState = rememberInitialState(prefs, api)

        setContent {
            DuitTheme {
                val scope = rememberCoroutineScope()
                var session by remember { mutableStateOf(prefs.load()) }
                var loginLoading by remember { mutableStateOf(false) }
                var loginError by remember { mutableStateOf<String?>(null) }
                var uiState by remember { mutableStateOf(initialCachedState) }
                var lastSentPayload by remember { mutableStateOf<ChatSendPayload?>(null) }
                var pendingPortalLaunch by remember { mutableStateOf<ClientActionItem?>(null) }
                val incomingDeepLink by deepLinkPortal
                LaunchedEffect(incomingDeepLink) {
                    val dl = incomingDeepLink
                    if (dl != null) {
                        pendingPortalLaunch = dl
                        deepLinkPortal.value = null
                    }
                }
                val notificationPermissionLauncher = rememberLauncherForActivityResult(
                    contract = ActivityResultContracts.RequestPermission(),
                    onResult = {}
                )

                fun refreshState(active: StoredSession, silent: Boolean = false) {
                    scope.launch {
                        uiState = uiState.copy(refreshing = true, bannerError = null, baseUrl = active.baseUrl)
                        api.fetchStateWithRaw(active.baseUrl, active.token)
                            .onSuccess { (st, rawJson) ->
                                prefs.saveCachedStateJson(rawJson)
                                if (st.unreadNotifications.isNotEmpty()) {
                                    val ackIds = DuitNotificationHelper.showNewNotifications(
                                        applicationContext,
                                        prefs,
                                        st.unreadNotifications
                                    )
                                    if (ackIds.isNotEmpty()) {
                                        scope.launch {
                                            api.ackNotifications(active.baseUrl, active.token, ackIds)
                                        }
                                    }
                                }
                                uiState = uiState.copy(
                                    userId = st.userId,
                                    whatsappConnected = st.whatsappConnected,
                                    turns = st.turns,
                                    pendingActions = st.pendingActions,
                                    connections = st.connections,
                                    tasks = st.tasks,
                                    jobs = st.jobs,
                                    refreshing = false,
                                    baseUrl = active.baseUrl
                                )
                            }
                            .onFailure { err ->
                                uiState = uiState.copy(
                                    refreshing = false,
                                    bannerError = if (silent) uiState.bannerError else (err.message ?: "Unable to refresh right now")
                                )
                            }
                    }
                }

                fun handleServerResponse(
                    resp: company.duit.app.data.ChatResponse,
                    baseTurns: List<TurnItem>,
                    insertedUserIndex: Int? = null,
                    audioB64: String? = null
                ) {
                    val currentTurns = if (
                        insertedUserIndex != null &&
                        !audioB64.isNullOrBlank() &&
                        resp.transcript.isNotBlank() &&
                        insertedUserIndex in baseTurns.indices
                    ) {
                        baseTurns.mapIndexed { idx, t ->
                            if (idx == insertedUserIndex) {
                                val updatedText = resp.transcript
                                t.copy(content = updatedText, bubbles = listOf(updatedText))
                            } else {
                                t
                            }
                        }
                    } else {
                        baseTurns
                    }
                    val assistantTurn = TurnItem(
                        role = "assistant",
                        content = resp.reply,
                        bubbles = resp.bubbles.ifEmpty { listOf(resp.reply) },
                        reaction = resp.reaction
                    )
                    val updatedTurns = currentTurns + assistantTurn
                    lastSentPayload = null
                    val portalAction = resp.clientActions.firstOrNull {
                        it.type == "open_web_portal" && it.url.isNotBlank()
                    }
                    if (portalAction != null) {
                        pendingPortalLaunch = portalAction
                    }
                    if (resp.schedule.isNotEmpty()) {
                        AlarmScheduler.applyScheduleDelta(applicationContext, prefs, resp.schedule)
                    }
                    uiState = uiState.copy(
                        busy = false,
                        turns = updatedTurns,
                        animatingTurnIndex = updatedTurns.lastIndex,
                        pendingActions = resp.pendingActions
                    )
                }

                fun sendChatMessage(active: StoredSession, payload: ChatSendPayload, appendUserBubble: Boolean) {
                    lastSentPayload = payload
                    scope.launch {
                        var insertedUserIndex: Int? = null
                        val nextTurns = if (appendUserBubble) {
                            val userTurn = TurnItem(
                                role = "user",
                                content = payload.displayText,
                                bubbles = listOf(payload.displayText),
                                reaction = ""
                            )
                            insertedUserIndex = uiState.turns.size
                            uiState.turns + userTurn
                        } else {
                            uiState.turns
                        }
                        val initialStatus = when {
                            !payload.audioB64.isNullOrBlank() -> "Listening"
                            payload.documents.isNotEmpty() -> "Reading attachment"
                            payload.imagesB64.isNotEmpty() -> "Viewing photo"
                            else -> "Typing"
                        }
                        uiState = uiState.copy(
                            busy = true,
                            liveStatusLabel = initialStatus,
                            animatingTurnIndex = null,
                            bannerError = null,
                            turns = nextTurns
                        )
                        api.streamChat(
                            baseUrl = active.baseUrl,
                            token = active.token,
                            message = payload.message,
                            imagesB64 = payload.imagesB64,
                            audioB64 = payload.audioB64,
                            audioSeconds = payload.audioSeconds,
                            documents = payload.documents,
                            onStatus = { _, label ->
                                uiState = uiState.copy(liveStatusLabel = label)
                            }
                        ).onSuccess { resp ->
                            handleServerResponse(
                                resp = resp,
                                baseTurns = uiState.turns,
                                insertedUserIndex = insertedUserIndex,
                                audioB64 = payload.audioB64
                            )
                        }.onFailure { err ->
                            uiState = uiState.copy(
                                busy = false,
                                bannerError = err.message ?: "Message couldn't be delivered"
                            )
                        }
                    }
                }

                LaunchedEffect(session?.token) {
                    val active = session
                    if (active != null) {
                        NotificationSyncWorker.schedule(applicationContext)
                        AlarmScheduler.rescheduleAll(applicationContext, prefs)
                        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
                            !DuitNotificationHelper.hasNotificationPermission(applicationContext)
                        ) {
                            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
                        }
                        refreshState(active, silent = uiState.turns.isNotEmpty())
                    }
                }

                AnimatedContent(
                    targetState = session,
                    transitionSpec = { fadeIn(tween(240)) togetherWith fadeOut(tween(180)) },
                    label = "root_session_transition"
                ) { activeSession ->
                    if (activeSession == null) {
                        LoginScreen(
                            initialBaseUrl = prefs.loadSavedBaseUrl(),
                            loading = loginLoading,
                            errorMessage = loginError,
                            onLogin = { url, phone, secret ->
                                scope.launch {
                                    loginLoading = true
                                    loginError = null
                                    api.login(url, secret, phone)
                                        .onSuccess { resp ->
                                            val cleanUrl = url.trim().trimEnd('/')
                                            prefs.save(cleanUrl, resp.token, resp.userId)
                                            uiState = uiState.copy(
                                                baseUrl = cleanUrl,
                                                appPrefs = prefs.loadAppPrefs()
                                            )
                                            session = StoredSession(cleanUrl, resp.token, resp.userId)
                                            loginLoading = false
                                        }
                                        .onFailure { err ->
                                            loginError = err.message ?: "Login failed"
                                            loginLoading = false
                                        }
                                }
                            }
                        )
                    } else {
                        MainScreen(
                            state = uiState,
                            onRefresh = { refreshState(activeSession, silent = false) },
                            onDismissError = {
                                uiState = uiState.copy(bannerError = null)
                            },
                            onShowNotice = { msg ->
                                uiState = uiState.copy(bannerError = msg)
                            },
                            onRetryLastChat = {
                                val last = lastSentPayload
                                if (last != null && !uiState.busy) {
                                    sendChatMessage(activeSession, last, appendUserBubble = false)
                                } else {
                                    refreshState(activeSession, silent = false)
                                }
                            },
                            onSendChat = { payload ->
                                sendChatMessage(activeSession, payload, appendUserBubble = true)
                            },
                            onAnimationFinished = {
                                uiState = uiState.copy(animatingTurnIndex = null)
                            },
                            onConfirmCard = { shortCode, approve ->
                                scope.launch {
                                    uiState = uiState.copy(
                                        busy = true,
                                        liveStatusLabel = if (approve) "Executing" else "Cancelling",
                                        bannerError = null
                                    )
                                    api.confirmAction(activeSession.baseUrl, activeSession.token, shortCode, approve)
                                        .onSuccess { resp ->
                                            handleServerResponse(
                                                resp = resp,
                                                baseTurns = uiState.turns
                                            )
                                        }
                                        .onFailure { err ->
                                            uiState = uiState.copy(
                                                busy = false,
                                                bannerError = err.message ?: "Confirmation failed"
                                            )
                                        }
                                }
                            },
                            onConnectProvider = { provider ->
                                scope.launch {
                                    api.createConnectUrl(activeSession.baseUrl, activeSession.token, provider)
                                        .onSuccess { resp ->
                                            openOAuthCustomTab(this@MainActivity, resp.url)
                                        }
                                        .onFailure { err ->
                                            uiState = uiState.copy(bannerError = err.message ?: "Connect failed")
                                        }
                                }
                            },
                            onSaveConnectorSecret = { provider, secret, tier ->
                                val res = api.saveConnectorSecret(activeSession.baseUrl, activeSession.token, provider, secret, tier)
                                if (res.isSuccess) {
                                    refreshState(activeSession, silent = true)
                                }
                                res
                            },
                            onDisconnectProvider = { provider ->
                                val res = api.disconnectProvider(activeSession.baseUrl, activeSession.token, provider)
                                if (res.isSuccess) {
                                    refreshState(activeSession, silent = true)
                                }
                                res
                            },
                            onFetchLocalUrl = { rawUrl ->
                                scope.launch {
                                    uiState = uiState.copy(
                                        busy = true,
                                        liveStatusLabel = "Reading page",
                                        bannerError = null
                                    )
                                    localWeb.fetchReadable(rawUrl)
                                        .onSuccess { summary ->
                                            uiState = uiState.copy(busy = false, localPagePreview = summary)
                                        }
                                        .onFailure { err ->
                                            uiState = uiState.copy(
                                                busy = false,
                                                bannerError = err.message ?: "Local read failed"
                                            )
                                        }
                                }
                            },
                            onDismissLocalPreview = {
                                uiState = uiState.copy(localPagePreview = null)
                            },
                            onUpdateAppPrefs = { updated ->
                                prefs.saveAppPrefs(updated)
                                uiState = uiState.copy(appPrefs = updated)
                            },
                            onUpdateBaseUrl = { updatedUrl ->
                                prefs.updateBaseUrl(updatedUrl)
                                val updatedSession = activeSession.copy(baseUrl = updatedUrl)
                                session = updatedSession
                                uiState = uiState.copy(baseUrl = updatedUrl)
                                refreshState(updatedSession)
                            },
                            onClearCacheAndReload = {
                                prefs.clearCachedStateOnly()
                                uiState = uiState.copy(turns = emptyList())
                                refreshState(activeSession)
                            },
                            onLogout = {
                                NotificationSyncWorker.cancel(applicationContext)
                                AlarmScheduler.cancelAll(applicationContext, prefs)
                                prefs.clearTokenKeepUrl()
                                session = null
                                uiState = DuitMainUiState(
                                    baseUrl = prefs.loadSavedBaseUrl(),
                                    appPrefs = prefs.loadAppPrefs()
                                )
                            },
                            onDeleteAccount = {
                                val res = api.deleteAccount(activeSession.baseUrl, activeSession.token)
                                if (res.isSuccess) {
                                    NotificationSyncWorker.cancel(applicationContext)
                                    AlarmScheduler.cancelAll(applicationContext, prefs)
                                    prefs.clearTokenKeepUrl()
                                    session = null
                                    uiState = DuitMainUiState(
                                        baseUrl = prefs.loadSavedBaseUrl(),
                                        appPrefs = prefs.loadAppPrefs()
                                    )
                                }
                                res
                            },
                            pendingPortalLaunch = pendingPortalLaunch,
                            onConsumedPortalLaunch = {
                                pendingPortalLaunch = null
                            }
                        )
                    }
                }
            }
        }
    }

    private fun rememberInitialState(prefs: SessionPrefs, api: DuitApiClient): DuitMainUiState {
        val appPrefs = prefs.loadAppPrefs()
        val stored = prefs.load() ?: return DuitMainUiState(
            baseUrl = prefs.loadSavedBaseUrl(),
            appPrefs = appPrefs
        )
        val cached = prefs.loadCachedStateJson()?.let { api.parseCachedState(it) }
            ?: return DuitMainUiState(baseUrl = stored.baseUrl, appPrefs = appPrefs)
        return DuitMainUiState(
            userId = cached.userId,
            whatsappConnected = cached.whatsappConnected,
            turns = cached.turns,
            pendingActions = cached.pendingActions,
            connections = cached.connections,
            tasks = cached.tasks,
            jobs = cached.jobs,
            baseUrl = stored.baseUrl,
            appPrefs = appPrefs
        )
    }
}
