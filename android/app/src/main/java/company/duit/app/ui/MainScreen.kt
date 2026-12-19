package company.duit.app.ui

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color as AndroidColor
import android.net.Uri
import android.util.Base64
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.browser.customtabs.CustomTabsIntent
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.spring
import androidx.compose.animation.core.tween
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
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
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.Logout
import androidx.compose.material.icons.automirrored.rounded.OpenInNew
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.ArrowUpward
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.DeleteSweep
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.Hub
import androidx.compose.material.icons.rounded.KeyboardArrowDown
import androidx.compose.material.icons.rounded.KeyboardArrowUp
import androidx.compose.material.icons.rounded.Language
import androidx.compose.material.icons.rounded.Mic
import androidx.compose.material.icons.rounded.PhotoCamera
import androidx.compose.material.icons.rounded.PhotoLibrary
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material.icons.rounded.Shield
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.VisibilityOff
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.scale
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import company.duit.app.BuildConfig
import company.duit.app.data.AppPreferences
import company.duit.app.data.ChatSendPayload
import company.duit.app.data.ClientActionItem
import company.duit.app.data.ConnectionItem
import company.duit.app.data.DocumentAttachmentInput
import company.duit.app.data.JobItem
import company.duit.app.data.PendingCard
import company.duit.app.data.SessionPrefs
import company.duit.app.data.TaskItem
import company.duit.app.data.TurnItem
import company.duit.app.engine.LocalPageSummary
import company.duit.app.engine.MediaAttachmentHelper
import company.duit.app.engine.RecordedAudio
import company.duit.app.engine.StagedAttachment
import company.duit.app.engine.VoiceRecorderHelper
import company.duit.app.ui.theme.DuitAmber
import company.duit.app.ui.theme.DuitCard
import company.duit.app.ui.theme.DuitDanger
import company.duit.app.ui.theme.DuitEmerald
import company.duit.app.ui.theme.DuitEmeraldSoft
import company.duit.app.ui.theme.DuitHairline
import company.duit.app.ui.theme.DuitHairlineStrong
import company.duit.app.ui.theme.DuitMidnight
import company.duit.app.ui.theme.DuitOrange
import company.duit.app.ui.theme.DuitOrangeBright
import company.duit.app.ui.theme.DuitOrangeSoft
import company.duit.app.ui.theme.DuitSky
import company.duit.app.ui.theme.DuitSurface
import company.duit.app.ui.theme.DuitSurfaceElevated
import company.duit.app.ui.theme.DuitTextMuted
import company.duit.app.ui.theme.DuitTextPrimary
import company.duit.app.ui.theme.DuitTextSecondary
import company.duit.app.ui.theme.DuitUserBorder
import company.duit.app.ui.theme.DuitUserBubble
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

data class DuitMainUiState(
    val userId: String = "",
    val whatsappConnected: Boolean = false,
    val turns: List<TurnItem> = emptyList(),
    val pendingActions: List<PendingCard> = emptyList(),
    val connections: List<ConnectionItem> = emptyList(),
    val tasks: List<TaskItem> = emptyList(),
    val jobs: List<JobItem> = emptyList(),
    val busy: Boolean = false,
    val liveStatusLabel: String = "Typing",
    val animatingTurnIndex: Int? = null,
    val refreshing: Boolean = false,
    val bannerError: String? = null,
    val localPagePreview: LocalPageSummary? = null,
    val baseUrl: String = "http://127.0.0.1:5122",
    val appPrefs: AppPreferences = AppPreferences()
)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun MainScreen(
    state: DuitMainUiState,
    onRefresh: () -> Unit,
    onDismissError: () -> Unit,
    onShowNotice: (String) -> Unit,
    onRetryLastChat: () -> Unit,
    onSendChat: (ChatSendPayload) -> Unit,
    onAnimationFinished: () -> Unit,
    onConfirmCard: (shortCode: String, approve: Boolean) -> Unit,
    onConnectProvider: (String) -> Unit,
    onSaveConnectorSecret: suspend (provider: String, secret: String, tier: String) -> Result<String>,
    onDisconnectProvider: suspend (provider: String) -> Result<Unit>,
    onFetchLocalUrl: (String) -> Unit,
    onDismissLocalPreview: () -> Unit,
    onUpdateAppPrefs: (AppPreferences) -> Unit,
    onUpdateBaseUrl: (String) -> Unit,
    onClearCacheAndReload: () -> Unit,
    onLogout: () -> Unit,
    onDeleteAccount: suspend () -> Result<Unit>,
    pendingPortalLaunch: ClientActionItem? = null,
    onConsumedPortalLaunch: () -> Unit = {}
) {
    var selectedTab by remember { mutableIntStateOf(0) }
    var showSettings by remember { mutableStateOf(false) }
    val context = LocalContext.current
    val haptics = LocalHapticFeedback.current
    fun triggerHaptic(type: HapticFeedbackType = HapticFeedbackType.TextHandleMove) {
        if (state.appPrefs.hapticsEnabled) {
            haptics.performHapticFeedback(type)
        }
    }

    val webLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.StartActivityForResult()
    ) { res ->
        if (res.resultCode == Activity.RESULT_OK) {
            val summary = res.data?.getStringExtra(PortalWebViewActivity.EXTRA_RESULT_SUMMARY)
            if (!summary.isNullOrBlank()) {
                val msg = "Here is what I found in the browser:\n$summary"
                onSendChat(ChatSendPayload(message = msg, displayText = msg))
            }
        }
    }

    fun openInAppBrowser(url: String, goal: String = "") {
        val intent = Intent(context, PortalWebViewActivity::class.java)
            .putExtra(PortalWebViewActivity.EXTRA_URL, url)
        if (goal.isNotBlank()) {
            intent.putExtra(PortalWebViewActivity.EXTRA_GOAL, goal)
        }
        webLauncher.launch(intent)
    }

    LaunchedEffect(pendingPortalLaunch) {
        val action = pendingPortalLaunch
        if (action != null && action.url.isNotBlank()) {
            openInAppBrowser(action.url, action.goal)
            onConsumedPortalLaunch()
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
        // Apple-style pitch-black top bar with official mascot + wordmark + pill tab switcher
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .background(DuitMidnight)
        ) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                DuitMascotAvatar(size = 30.dp)
                Spacer(modifier = Modifier.width(10.dp))
                DuitWordmark(height = 18.dp)
                Spacer(modifier = Modifier.width(8.dp))
                Box(
                    modifier = Modifier
                        .size(7.dp)
                        .clip(CircleShape)
                        .background(if (state.whatsappConnected) DuitEmerald else DuitAmber)
                )

                Spacer(modifier = Modifier.weight(1f))

                // Compact segmented control
                AppleSegmentedTabs(
                    selectedTab = selectedTab,
                    hasPending = state.pendingActions.isNotEmpty(),
                    onSelect = { idx ->
                        haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                        selectedTab = idx
                    }
                )

                Spacer(modifier = Modifier.width(6.dp))

                IconButton(
                    onClick = {
                        triggerHaptic()
                        onRefresh()
                    },
                    modifier = Modifier.size(34.dp)
                ) {
                    if (state.refreshing) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(15.dp),
                            strokeWidth = 1.8.dp,
                            color = DuitTextMuted
                        )
                    } else {
                        Icon(
                            Icons.Rounded.Refresh,
                            contentDescription = "Refresh",
                            tint = DuitTextMuted,
                            modifier = Modifier.size(18.dp)
                        )
                    }
                }
                IconButton(
                    onClick = {
                        triggerHaptic()
                        showSettings = true
                    },
                    modifier = Modifier.size(34.dp)
                ) {
                    Icon(
                        Icons.Rounded.Settings,
                        contentDescription = "Settings",
                        tint = DuitTextMuted,
                        modifier = Modifier.size(18.dp)
                    )
                }
            }
            HorizontalDivider(thickness = 0.5.dp, color = DuitHairline)
        }

        if (showSettings) {
            SettingsSheet(
                state = state,
                onDismiss = { showSettings = false },
                onUpdateAppPrefs = onUpdateAppPrefs,
                onUpdateBaseUrl = onUpdateBaseUrl,
                onOpenApps = {
                    showSettings = false
                    selectedTab = 1
                },
                onClearCacheAndReload = {
                    showSettings = false
                    onClearCacheAndReload()
                },
                onLogout = {
                    showSettings = false
                    onLogout()
                },
                onDeleteAccount = {
                    val res = onDeleteAccount()
                    if (res.isSuccess) {
                        showSettings = false
                    }
                    res
                }
            )
        }

        // Main screen body with crisp crossfade
        AnimatedContent(
            targetState = selectedTab,
            transitionSpec = { fadeIn(tween(180)) togetherWith fadeOut(tween(120)) },
            modifier = Modifier.weight(1f),
            label = "main_tabs"
        ) { tab ->
            when (tab) {
                0 -> ChatTab(
                    state = state,
                    onSendChat = onSendChat,
                    onDismissError = onDismissError,
                    onShowNotice = onShowNotice,
                    onRetryLastChat = onRetryLastChat,
                    onAnimationFinished = onAnimationFinished,
                    onConfirmCard = onConfirmCard,
                    onFetchLocalUrl = onFetchLocalUrl,
                    onDismissLocalPreview = onDismissLocalPreview,
                    onOpenInAppBrowser = ::openInAppBrowser
                )
                1 -> ConnectionsTab(
                    connections = state.connections,
                    onConnect = onConnectProvider,
                    onSaveSecret = onSaveConnectorSecret,
                    onDisconnect = onDisconnectProvider
                )
                2 -> ScheduleTab(
                    pendingActions = state.pendingActions,
                    tasks = state.tasks,
                    jobs = state.jobs,
                    onConfirmCard = onConfirmCard
                )
            }
        }
    }
}

@Composable
private fun AppleSegmentedTabs(
    selectedTab: Int,
    hasPending: Boolean,
    onSelect: (Int) -> Unit
) {
    val labels = listOf("Chat", "Apps", "Tasks")
    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(18.dp))
            .background(DuitSurface)
            .border(0.6.dp, DuitHairline, RoundedCornerShape(18.dp))
            .padding(3.dp),
        horizontalArrangement = Arrangement.spacedBy(2.dp)
    ) {
        labels.forEachIndexed { idx, title ->
            val selected = selectedTab == idx
            val bgColor by animateColorAsState(
                targetValue = if (selected) DuitCard else Color.Transparent,
                animationSpec = tween(160),
                label = "tab_bg"
            )
            val txtColor by animateColorAsState(
                targetValue = if (selected) DuitTextPrimary else DuitTextMuted,
                animationSpec = tween(160),
                label = "tab_txt"
            )
            Row(
                modifier = Modifier
                    .clip(RoundedCornerShape(15.dp))
                    .background(bgColor)
                    .clickable { onSelect(idx) }
                    .padding(horizontal = 10.dp, vertical = 5.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text(
                    text = title,
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
                    color = txtColor
                )
                if (idx == 2 && hasPending) {
                    Spacer(modifier = Modifier.width(4.dp))
                    Box(
                        modifier = Modifier
                            .size(5.dp)
                            .clip(CircleShape)
                            .background(DuitAmber)
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class, ExperimentalMaterial3Api::class)
@Composable
private fun ChatTab(
    state: DuitMainUiState,
    onSendChat: (ChatSendPayload) -> Unit,
    onDismissError: () -> Unit,
    onShowNotice: (String) -> Unit,
    onRetryLastChat: () -> Unit,
    onAnimationFinished: () -> Unit,
    onConfirmCard: (String, Boolean) -> Unit,
    onFetchLocalUrl: (String) -> Unit,
    onDismissLocalPreview: () -> Unit,
    onOpenInAppBrowser: (String) -> Unit
) {
    var draft by remember { mutableStateOf("") }
    var showAttachmentSheet by remember { mutableStateOf(false) }
    val stagedAttachments = remember { mutableStateListOf<StagedAttachment>() }
    val listState = rememberLazyListState()
    val context = LocalContext.current
    val haptics = LocalHapticFeedback.current
    val clipboard = LocalClipboardManager.current
    val uiScope = rememberCoroutineScope()

    val voiceRecorder = remember { VoiceRecorderHelper() }
    val recordingState by voiceRecorder.meterState.collectAsState()

    DisposableEffect(Unit) {
        onDispose { voiceRecorder.cancel() }
    }

    fun sendVoiceNote(recorded: RecordedAudio) {
        val imgs = stagedAttachments.filterIsInstance<StagedAttachment.Image>().map { it.base64Jpeg }
        val docs = stagedAttachments.filterIsInstance<StagedAttachment.Document>()
            .map { DocumentAttachmentInput(it.displayName, it.base64Data) }
        val noteDraft = draft.trim()
        draft = ""
        stagedAttachments.clear()
        uiScope.launch {
            val audioB64 = withContext(Dispatchers.Default) {
                Base64.encodeToString(recorded.wavBytes, Base64.NO_WRAP)
            }
            val display = if (noteDraft.isNotBlank()) {
                "Voice note (${recorded.durationSeconds}s)\n\n$noteDraft"
            } else {
                "Voice note (${recorded.durationSeconds}s)"
            }
            onSendChat(
                ChatSendPayload(
                    message = noteDraft,
                    imagesB64 = imgs,
                    documents = docs,
                    audioB64 = audioB64,
                    audioSeconds = recorded.durationSeconds,
                    displayText = display
                )
            )
        }
    }

    fun startRecordingSession() {
        val started = voiceRecorder.startRecording { autoAudio ->
            uiScope.launch {
                sendVoiceNote(autoAudio)
            }
        }
        if (started) {
            if (state.appPrefs.hapticsEnabled) {
                haptics.performHapticFeedback(HapticFeedbackType.LongPress)
            }
        } else {
            onShowNotice("Microphone is unavailable right now.")
        }
    }

    val micPermissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission()
    ) { granted ->
        if (granted) {
            startRecordingSession()
        } else {
            onShowNotice("Allow microphone access to send voice notes.")
        }
    }

    val photoPickerLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.PickMultipleVisualMedia(MediaAttachmentHelper.MAX_IMAGE_ATTACHMENTS)
    ) { uris ->
        if (uris.isEmpty()) return@rememberLauncherForActivityResult
        uiScope.launch {
            val existingImgs = stagedAttachments.count { it is StagedAttachment.Image }
            val remainingSlots = (MediaAttachmentHelper.MAX_IMAGE_ATTACHMENTS - existingImgs).coerceAtLeast(0)
            if (remainingSlots == 0) {
                onShowNotice("You can attach up to 4 images per message.")
                return@launch
            }
            for (uri in uris.take(remainingSlots)) {
                val res = withContext(Dispatchers.IO) {
                    MediaAttachmentHelper.stageImageUri(context, uri)
                }
                res.onSuccess { stagedAttachments.add(it) }
                    .onFailure { onShowNotice(it.message ?: "Couldn't attach image") }
            }
        }
    }

    val cameraLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.TakePicturePreview()
    ) { bmp ->
        if (bmp == null) return@rememberLauncherForActivityResult
        uiScope.launch {
            val existingImgs = stagedAttachments.count { it is StagedAttachment.Image }
            if (existingImgs >= MediaAttachmentHelper.MAX_IMAGE_ATTACHMENTS) {
                onShowNotice("You can attach up to 4 images per message.")
                return@launch
            }
            val res = withContext(Dispatchers.IO) {
                MediaAttachmentHelper.stageCameraBitmap(bmp)
            }
            res.onSuccess { stagedAttachments.add(it) }
                .onFailure { onShowNotice(it.message ?: "Couldn't attach photo") }
        }
    }

    val docPickerLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.OpenMultipleDocuments()
    ) { uris ->
        if (uris.isEmpty()) return@rememberLauncherForActivityResult
        uiScope.launch {
            val existingDocs = stagedAttachments.count { it is StagedAttachment.Document }
            val remainingSlots = (MediaAttachmentHelper.MAX_DOC_ATTACHMENTS - existingDocs).coerceAtLeast(0)
            if (remainingSlots == 0) {
                onShowNotice("You can attach up to 3 documents per message.")
                return@launch
            }
            for (uri in uris.take(remainingSlots)) {
                val res = withContext(Dispatchers.IO) {
                    MediaAttachmentHelper.stageDocumentUri(context, uri)
                }
                res.onSuccess { stagedAttachments.add(it) }
                    .onFailure { onShowNotice(it.message ?: "Couldn't attach document") }
            }
        }
    }

    fun sendDraftAndAttachments() {
        if (state.busy) return
        val text = draft.trim()
        val imgs = stagedAttachments.filterIsInstance<StagedAttachment.Image>().map { it.base64Jpeg }
        val docs = stagedAttachments.filterIsInstance<StagedAttachment.Document>()
            .map { DocumentAttachmentInput(it.displayName, it.base64Data) }
        if (text.isEmpty() && imgs.isEmpty() && docs.isEmpty()) return

        if (state.appPrefs.hapticsEnabled) {
            haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
        }
        val attachSummary = buildList {
            if (imgs.size == 1) add("Photo")
            else if (imgs.size > 1) add("${imgs.size} Photos")
            docs.forEach { add(it.name) }
        }.joinToString(" • ")

        val displayText = when {
            attachSummary.isBlank() -> text
            text.isBlank() -> attachSummary
            else -> "$attachSummary\n\n$text"
        }

        draft = ""
        stagedAttachments.clear()
        onSendChat(
            ChatSendPayload(
                message = text,
                imagesB64 = imgs,
                documents = docs,
                displayText = displayText
            )
        )
    }

    if (showAttachmentSheet) {
        AttachmentPickerSheet(
            onDismiss = { showAttachmentSheet = false },
            onPickPhotos = {
                showAttachmentSheet = false
                photoPickerLauncher.launch(
                    PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly)
                )
            },
            onTakePhoto = {
                showAttachmentSheet = false
                cameraLauncher.launch(null)
            },
            onPickDocuments = {
                showAttachmentSheet = false
                docPickerLauncher.launch(
                    arrayOf(
                        "application/pdf",
                        "application/msword",
                        "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
                        "application/vnd.ms-excel",
                        "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
                        "text/plain",
                        "text/csv"
                    )
                )
            }
        )
    }

    LaunchedEffect(state.turns.size, state.busy, state.animatingTurnIndex) {
        val targetIdx = (state.turns.size + if (state.busy) 1 else 0) - 1
        if (targetIdx >= 0) {
            listState.animateScrollToItem(targetIdx)
        }
    }

    Column(modifier = Modifier.fillMaxSize()) {
        AnimatedVisibility(visible = !state.bannerError.isNullOrBlank()) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 14.dp, vertical = 6.dp)
                    .clip(RoundedCornerShape(14.dp))
                    .background(DuitSurfaceElevated)
                    .border(0.7.dp, DuitDanger.copy(alpha = 0.4f), RoundedCornerShape(14.dp))
                    .padding(horizontal = 12.dp, vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text(
                    text = state.bannerError.orEmpty(),
                    color = DuitTextPrimary,
                    style = MaterialTheme.typography.bodySmall,
                    modifier = Modifier.weight(1f)
                )
                Spacer(modifier = Modifier.width(8.dp))
                Text(
                    text = "Try again",
                    color = DuitOrange,
                    style = MaterialTheme.typography.labelSmall,
                    fontWeight = FontWeight.SemiBold,
                    modifier = Modifier
                        .clip(RoundedCornerShape(8.dp))
                        .background(DuitOrangeSoft)
                        .clickable { onRetryLastChat() }
                        .padding(horizontal = 9.dp, vertical = 4.dp)
                )
                Spacer(modifier = Modifier.width(6.dp))
                IconButton(onClick = onDismissError, modifier = Modifier.size(22.dp)) {
                    Icon(
                        Icons.Rounded.Close,
                        contentDescription = "Dismiss",
                        tint = DuitTextMuted,
                        modifier = Modifier.size(15.dp)
                    )
                }
            }
        }

        if (state.turns.isEmpty() && !state.busy) {
            // Clean consumer centered empty hero with mascot + crisp starter pills
            Box(
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth()
                    .padding(horizontal = 24.dp),
                contentAlignment = Alignment.Center
            ) {
                Column(horizontalAlignment = Alignment.CenterHorizontally) {
                    DuitMascotAvatar(size = 82.dp, breathing = true)
                    Spacer(modifier = Modifier.height(18.dp))
                    Text(
                        text = "What can I help with?",
                        style = MaterialTheme.typography.headlineMedium,
                        color = DuitTextPrimary
                    )
                    Spacer(modifier = Modifier.height(6.dp))
                    Text(
                        text = "Messages, voice notes, files, schedule, or connected apps.",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted
                    )
                    Spacer(modifier = Modifier.height(22.dp))
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.CenterHorizontally),
                        verticalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        listOf(
                            "Check unread emails",
                            "Today's schedule",
                            "Find internships",
                            "Daily briefing"
                        ).forEach { prompt ->
                            Box(
                                modifier = Modifier
                                    .clip(RoundedCornerShape(20.dp))
                                    .background(DuitSurface)
                                    .border(0.6.dp, DuitHairlineStrong, RoundedCornerShape(20.dp))
                                    .clickable {
                                        haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                                        onSendChat(ChatSendPayload(message = prompt, displayText = prompt))
                                    }
                                    .padding(horizontal = 14.dp, vertical = 9.dp)
                            ) {
                                Text(
                                    text = prompt,
                                    style = MaterialTheme.typography.labelLarge,
                                    color = DuitTextSecondary
                                )
                            }
                        }
                    }
                }
            }
        } else {
            LazyColumn(
                state = listState,
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth(),
                contentPadding = PaddingValues(horizontal = 16.dp, vertical = 14.dp),
                verticalArrangement = Arrangement.spacedBy(16.dp)
            ) {
                itemsIndexed(
                    items = state.turns,
                    key = { index, _ -> "turn_$index" }
                ) { index, turn ->
                    val isUser = turn.role == "user"
                    val bubbles = remember(turn) {
                        turn.bubbles.ifEmpty { listOf(turn.content) }.filter { it.isNotBlank() }
                    }
                    val mergedText = remember(bubbles, turn.content) {
                        if (bubbles.isNotEmpty()) bubbles.joinToString("\n\n") else turn.content
                    }

                    if (isUser) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .animateItem(
                                    fadeInSpec = tween(200),
                                    placementSpec = spring(stiffness = Spring.StiffnessMediumLow)
                                ),
                            horizontalArrangement = Arrangement.End
                        ) {
                            Box(
                                modifier = Modifier
                                    .widthIn(max = 304.dp)
                                    .clip(RoundedCornerShape(18.dp, 18.dp, 4.dp, 18.dp))
                                    .background(DuitUserBubble)
                                    .border(0.75.dp, DuitUserBorder, RoundedCornerShape(18.dp, 18.dp, 4.dp, 18.dp))
                                    .padding(horizontal = 14.dp, vertical = 10.dp)
                            ) {
                                Text(
                                    text = mergedText,
                                    style = MaterialTheme.typography.bodyLarge,
                                    color = DuitTextPrimary
                                )
                            }
                        }
                    } else {
                        // WhatsApp-style stacked conversational bubbles in pitch-black Apple finish
                        val shouldAnimate = state.appPrefs.typewriterEnabled && state.animatingTurnIndex == index
                        var copied by remember { mutableStateOf(false) }
                        val firstUrl = remember(mergedText) {
                            Regex("https?://[^\\s)\\]>]+").find(mergedText)?.value
                        }

                        Column(
                            modifier = Modifier
                                .fillMaxWidth()
                                .animateItem(
                                    fadeInSpec = tween(220),
                                    placementSpec = spring(stiffness = Spring.StiffnessMediumLow)
                                ),
                            horizontalAlignment = Alignment.Start
                        ) {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                DuitMascotAvatar(size = 22.dp)
                                Spacer(modifier = Modifier.width(7.dp))
                                Text(
                                    text = "duit",
                                    style = MaterialTheme.typography.labelLarge,
                                    fontWeight = FontWeight.SemiBold,
                                    color = DuitTextPrimary
                                )
                            }

                            Spacer(modifier = Modifier.height(6.dp))

                            Column(
                                modifier = Modifier.padding(start = 26.dp),
                                verticalArrangement = Arrangement.spacedBy(5.dp),
                                horizontalAlignment = Alignment.Start
                            ) {
                                bubbles.forEachIndexed { bIdx, bubbleText ->
                                    val bubbleShape = if (bIdx == 0) {
                                        RoundedCornerShape(4.dp, 18.dp, 18.dp, 18.dp)
                                    } else {
                                        RoundedCornerShape(14.dp, 18.dp, 18.dp, 18.dp)
                                    }
                                    val isLastBubble = bIdx == bubbles.lastIndex

                                    Box(
                                        modifier = Modifier
                                            .widthIn(max = 314.dp)
                                            .clip(bubbleShape)
                                            .background(DuitSurfaceElevated)
                                            .border(0.6.dp, DuitHairline, bubbleShape)
                                            .padding(horizontal = 14.dp, vertical = 10.dp)
                                    ) {
                                        StreamingAssistantText(
                                            fullText = bubbleText,
                                            animateReveal = shouldAnimate && isLastBubble,
                                            onRevealComplete = {
                                                if (isLastBubble) onAnimationFinished()
                                            },
                                            onOpenUrl = onOpenInAppBrowser
                                        )
                                    }
                                }
                            }

                            if (!shouldAnimate) {
                                Spacer(modifier = Modifier.height(6.dp))
                                Row(
                                    modifier = Modifier.padding(start = 28.dp),
                                    horizontalArrangement = Arrangement.spacedBy(10.dp),
                                    verticalAlignment = Alignment.CenterVertically
                                ) {
                                    if (turn.reaction.isNotBlank()) {
                                        Box(
                                            modifier = Modifier
                                                .clip(RoundedCornerShape(10.dp))
                                                .background(DuitSurfaceElevated)
                                                .border(0.5.dp, DuitHairline, RoundedCornerShape(10.dp))
                                                .padding(horizontal = 7.dp, vertical = 2.dp)
                                        ) {
                                            Text(
                                                text = turn.reaction,
                                                style = MaterialTheme.typography.labelSmall
                                            )
                                        }
                                    }

                                    Row(
                                        modifier = Modifier
                                            .clip(RoundedCornerShape(10.dp))
                                            .clickable {
                                                if (state.appPrefs.hapticsEnabled) {
                                                    haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                                                }
                                                clipboard.setText(AnnotatedString(mergedText))
                                                copied = true
                                                uiScope.launch {
                                                    delay(1500)
                                                    copied = false
                                                }
                                            }
                                            .padding(horizontal = 6.dp, vertical = 4.dp),
                                        verticalAlignment = Alignment.CenterVertically
                                    ) {
                                        Icon(
                                            imageVector = if (copied) Icons.Rounded.Check else Icons.Rounded.ContentCopy,
                                            contentDescription = "Copy",
                                            tint = if (copied) DuitEmerald else DuitTextMuted,
                                            modifier = Modifier.size(14.dp)
                                        )
                                        Spacer(modifier = Modifier.width(4.dp))
                                        Text(
                                            text = if (copied) "Copied" else "Copy",
                                            style = MaterialTheme.typography.labelSmall,
                                            color = if (copied) DuitEmerald else DuitTextMuted
                                        )
                                    }

                                    if (firstUrl != null) {
                                        Row(
                                            modifier = Modifier
                                                .clip(RoundedCornerShape(10.dp))
                                                .background(DuitSurface)
                                                .border(0.5.dp, DuitHairline, RoundedCornerShape(10.dp))
                                                .clickable { onOpenInAppBrowser(firstUrl) }
                                                .padding(horizontal = 9.dp, vertical = 4.dp),
                                            verticalAlignment = Alignment.CenterVertically
                                        ) {
                                            Icon(
                                                imageVector = Icons.AutoMirrored.Rounded.OpenInNew,
                                                contentDescription = null,
                                                tint = DuitSky,
                                                modifier = Modifier.size(13.dp)
                                            )
                                            Spacer(modifier = Modifier.width(4.dp))
                                            Text(
                                                text = "Open in Browser",
                                                style = MaterialTheme.typography.labelSmall,
                                                color = DuitSky
                                            )
                                        }
                                    }
                                }
                            }
                        }
                    }
                }

                if (state.busy) {
                    item(key = "live_thinking_dots") {
                        DuitThinkingIndicator(
                            statusLabel = state.liveStatusLabel,
                            modifier = Modifier.animateItem(fadeInSpec = tween(180))
                        )
                    }
                }
            }
        }

        // On-device single-core local web preview sheet
        AnimatedVisibility(
            visible = state.localPagePreview != null,
            enter = fadeIn() + expandVertically(),
            exit = fadeOut() + shrinkVertically()
        ) {
            state.localPagePreview?.let { preview ->
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 14.dp, vertical = 6.dp)
                        .clip(RoundedCornerShape(18.dp))
                        .background(DuitSurfaceElevated)
                        .border(0.6.dp, DuitHairlineStrong, RoundedCornerShape(18.dp))
                        .padding(14.dp)
                ) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Icon(
                            Icons.Rounded.Language,
                            contentDescription = null,
                            tint = DuitSky,
                            modifier = Modifier.size(18.dp)
                        )
                        Spacer(modifier = Modifier.width(8.dp))
                        Text(
                            text = preview.title,
                            style = MaterialTheme.typography.labelLarge,
                            color = DuitTextPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier.weight(1f)
                        )
                        IconButton(onClick = onDismissLocalPreview, modifier = Modifier.size(26.dp)) {
                            Icon(
                                Icons.Rounded.Close,
                                contentDescription = "Close",
                                tint = DuitTextMuted,
                                modifier = Modifier.size(16.dp)
                            )
                        }
                    }
                    Spacer(modifier = Modifier.height(4.dp))
                    Text(
                        text = preview.excerpt.take(200),
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted,
                        maxLines = 3,
                        overflow = TextOverflow.Ellipsis
                    )
                    Spacer(modifier = Modifier.height(10.dp))
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        OutlinedButton(
                            onClick = { onOpenInAppBrowser(preview.url) },
                            shape = RoundedCornerShape(16.dp)
                        ) {
                            Text("Open Page")
                        }
                        Button(
                            onClick = {
                                val msg = "Summarize this page (${preview.url}):\n${preview.excerpt}"
                                onSendChat(ChatSendPayload(message = msg, displayText = msg))
                                onDismissLocalPreview()
                            },
                            shape = RoundedCornerShape(16.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = DuitOrange,
                                contentColor = Color(0xFF1A0B00)
                            )
                        ) {
                            Text("Summarize with DUIT")
                        }
                    }
                }
            }
        }

        // Interactive Sentinel Confirmation Cards
        state.pendingActions.forEach { card ->
            SentinelActionCard(
                card = card,
                busy = state.busy,
                onApprove = {
                    haptics.performHapticFeedback(HapticFeedbackType.LongPress)
                    onConfirmCard(card.shortCode, true)
                },
                onCancel = {
                    haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                    onConfirmCard(card.shortCode, false)
                }
            )
        }

        // Floating Apple-style capsule composer with + attachments & live voice note mic
        val urlInDraft = remember(draft) { Regex("https?://[^\\s]+").find(draft)?.value }
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 14.dp, vertical = 10.dp)
        ) {
            AnimatedVisibility(visible = urlInDraft != null) {
                Row(
                    modifier = Modifier.padding(bottom = 8.dp, start = 4.dp),
                    horizontalArrangement = Arrangement.spacedBy(8.dp)
                ) {
                    Row(
                        modifier = Modifier
                            .clip(RoundedCornerShape(16.dp))
                            .background(DuitSurfaceElevated)
                            .border(0.6.dp, DuitHairlineStrong, RoundedCornerShape(16.dp))
                            .clickable { urlInDraft?.let(onFetchLocalUrl) }
                            .padding(horizontal = 12.dp, vertical = 6.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Icon(
                            Icons.Rounded.Language,
                            contentDescription = null,
                            tint = DuitSky,
                            modifier = Modifier.size(15.dp)
                        )
                        Spacer(modifier = Modifier.width(6.dp))
                        Text(
                            text = "Quick summary",
                            style = MaterialTheme.typography.labelSmall,
                            color = DuitTextSecondary
                        )
                    }
                    Row(
                        modifier = Modifier
                            .clip(RoundedCornerShape(16.dp))
                            .background(DuitOrangeSoft)
                            .border(0.6.dp, DuitOrange.copy(alpha = 0.45f), RoundedCornerShape(16.dp))
                            .clickable { urlInDraft?.let(onOpenInAppBrowser) }
                            .padding(horizontal = 12.dp, vertical = 6.dp),
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Icon(
                            Icons.AutoMirrored.Rounded.OpenInNew,
                            contentDescription = null,
                            tint = DuitOrange,
                            modifier = Modifier.size(14.dp)
                        )
                        Spacer(modifier = Modifier.width(6.dp))
                        Text(
                            text = "Open in Browser",
                            style = MaterialTheme.typography.labelSmall,
                            color = DuitOrange
                        )
                    }
                }
            }

            AnimatedVisibility(visible = stagedAttachments.isNotEmpty()) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .horizontalScroll(rememberScrollState())
                        .padding(bottom = 8.dp, start = 2.dp, end = 2.dp),
                    horizontalArrangement = Arrangement.spacedBy(8.dp)
                ) {
                    stagedAttachments.forEach { item ->
                        Row(
                            modifier = Modifier
                                .clip(RoundedCornerShape(14.dp))
                                .background(DuitSurfaceElevated)
                                .border(0.6.dp, DuitHairlineStrong, RoundedCornerShape(14.dp))
                                .padding(horizontal = 8.dp, vertical = 6.dp),
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            when (item) {
                                is StagedAttachment.Image -> {
                                    val bmp = item.thumbnail
                                    if (bmp != null) {
                                        Image(
                                            bitmap = bmp.asImageBitmap(),
                                            contentDescription = item.displayName,
                                            contentScale = ContentScale.Crop,
                                            modifier = Modifier
                                                .size(28.dp)
                                                .clip(RoundedCornerShape(8.dp))
                                        )
                                    } else {
                                        Icon(
                                            Icons.Rounded.PhotoLibrary,
                                            contentDescription = null,
                                            tint = DuitOrange,
                                            modifier = Modifier.size(18.dp)
                                        )
                                    }
                                }
                                is StagedAttachment.Document -> {
                                    Icon(
                                        Icons.Rounded.Description,
                                        contentDescription = null,
                                        tint = DuitOrange,
                                        modifier = Modifier.size(18.dp)
                                    )
                                }
                            }
                            Spacer(modifier = Modifier.width(6.dp))
                            Column(modifier = Modifier.widthIn(max = 120.dp)) {
                                Text(
                                    text = item.displayName,
                                    style = MaterialTheme.typography.labelSmall,
                                    color = DuitTextPrimary,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis
                                )
                                Text(
                                    text = MediaAttachmentHelper.formatBytes(item.byteSize),
                                    style = MaterialTheme.typography.labelSmall,
                                    color = DuitTextMuted
                                )
                            }
                            Spacer(modifier = Modifier.width(6.dp))
                            Box(
                                modifier = Modifier
                                    .size(20.dp)
                                    .clip(CircleShape)
                                    .background(DuitCard)
                                    .clickable { stagedAttachments.removeAll { it.id == item.id } },
                                contentAlignment = Alignment.Center
                            ) {
                                Icon(
                                    Icons.Rounded.Close,
                                    contentDescription = "Remove attachment",
                                    tint = DuitTextMuted,
                                    modifier = Modifier.size(12.dp)
                                )
                            }
                        }
                    }
                }
            }

            val hasContent = draft.isNotBlank() || stagedAttachments.isNotEmpty()
            val canSend = !state.busy && hasContent
            val sendBtnScale by animateFloatAsState(
                targetValue = if (canSend || recordingState.isRecording) 1.0f else 0.94f,
                animationSpec = spring(dampingRatio = Spring.DampingRatioMediumBouncy),
                label = "send_scale"
            )

            Box(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(26.dp))
                    .background(DuitSurface)
                    .border(
                        width = 0.75.dp,
                        color = if (recordingState.isRecording) DuitOrange.copy(alpha = 0.55f) else DuitHairlineStrong,
                        shape = RoundedCornerShape(26.dp)
                    )
                    .padding(horizontal = 7.dp, vertical = 7.dp)
            ) {
                AnimatedContent(
                    targetState = recordingState.isRecording,
                    transitionSpec = { fadeIn(tween(160)) togetherWith fadeOut(tween(140)) },
                    label = "composer_voice_toggle"
                ) { isRec ->
                    if (isRec) {
                        VoiceRecordingRow(
                            elapsedSeconds = recordingState.elapsedSeconds,
                            amplitude = recordingState.amplitude,
                            onCancel = {
                                if (state.appPrefs.hapticsEnabled) {
                                    haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                                }
                                voiceRecorder.cancel()
                            },
                            onSend = {
                                val recorded = voiceRecorder.stopAndGetWav()
                                if (recorded != null) {
                                    sendVoiceNote(recorded)
                                } else {
                                    onShowNotice("Voice note was too short.")
                                }
                            }
                        )
                    } else {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            Box(
                                modifier = Modifier
                                    .size(34.dp)
                                    .clip(CircleShape)
                                    .background(DuitCard)
                                    .clickable(enabled = !state.busy) {
                                        if (state.appPrefs.hapticsEnabled) {
                                            haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                                        }
                                        showAttachmentSheet = true
                                    },
                                contentAlignment = Alignment.Center
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.Add,
                                    contentDescription = "Add attachment",
                                    tint = if (state.busy) DuitTextMuted else DuitTextPrimary,
                                    modifier = Modifier.size(20.dp)
                                )
                            }

                            Spacer(modifier = Modifier.width(10.dp))

                            Box(
                                modifier = Modifier
                                    .weight(1f)
                                    .padding(vertical = 6.dp),
                                contentAlignment = Alignment.CenterStart
                            ) {
                                if (draft.isEmpty()) {
                                    Text(
                                        text = if (stagedAttachments.isNotEmpty()) "Add a caption or question..." else "Message DUIT",
                                        style = MaterialTheme.typography.bodyLarge,
                                        color = DuitTextMuted
                                    )
                                }
                                BasicTextField(
                                    value = draft,
                                    onValueChange = { draft = it },
                                    textStyle = MaterialTheme.typography.bodyLarge.copy(color = DuitTextPrimary),
                                    cursorBrush = SolidColor(DuitOrange),
                                    maxLines = 5,
                                    modifier = Modifier.fillMaxWidth()
                                )
                            }

                            Spacer(modifier = Modifier.width(8.dp))

                            Box(
                                modifier = Modifier
                                    .size(36.dp)
                                    .scale(sendBtnScale)
                                    .clip(CircleShape)
                                    .background(
                                        when {
                                            state.busy -> DuitCard
                                            canSend -> DuitOrange
                                            else -> DuitOrangeSoft
                                        }
                                    )
                                    .clickable(enabled = !state.busy) {
                                        if (canSend) {
                                            sendDraftAndAttachments()
                                        } else {
                                            val perm = ContextCompat.checkSelfPermission(
                                                context,
                                                Manifest.permission.RECORD_AUDIO
                                            )
                                            if (perm == PackageManager.PERMISSION_GRANTED) {
                                                startRecordingSession()
                                            } else {
                                                micPermissionLauncher.launch(Manifest.permission.RECORD_AUDIO)
                                            }
                                        }
                                    },
                                contentAlignment = Alignment.Center
                            ) {
                                when {
                                    state.busy -> {
                                        CircularProgressIndicator(
                                            modifier = Modifier.size(16.dp),
                                            strokeWidth = 2.dp,
                                            color = DuitOrange
                                        )
                                    }
                                    canSend -> {
                                        Icon(
                                            imageVector = Icons.Rounded.ArrowUpward,
                                            contentDescription = "Send",
                                            tint = Color(0xFF1A0B00),
                                            modifier = Modifier.size(19.dp)
                                        )
                                    }
                                    else -> {
                                        Icon(
                                            imageVector = Icons.Rounded.Mic,
                                            contentDescription = "Record voice note",
                                            tint = DuitOrange,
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

@Composable
private fun VoiceRecordingRow(
    elapsedSeconds: Int,
    amplitude: Float,
    onCancel: () -> Unit,
    onSend: () -> Unit
) {
    val pulse = rememberInfiniteTransition(label = "voice_rec_pulse")
    val dotAlpha by pulse.animateFloat(
        initialValue = 0.35f,
        targetValue = 1f,
        animationSpec = infiniteRepeatable(tween(550), RepeatMode.Reverse),
        label = "rec_dot"
    )
    val mins = elapsedSeconds / 60
    val secs = elapsedSeconds % 60
    val timerLabel = "$mins:${secs.toString().padStart(2, '0')}"

    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically
    ) {
        Box(
            modifier = Modifier
                .size(34.dp)
                .clip(CircleShape)
                .background(DuitDanger.copy(alpha = 0.16f))
                .clickable(onClick = onCancel),
            contentAlignment = Alignment.Center
        ) {
            Icon(
                imageVector = Icons.Rounded.Close,
                contentDescription = "Cancel recording",
                tint = DuitDanger,
                modifier = Modifier.size(18.dp)
            )
        }

        Spacer(modifier = Modifier.width(12.dp))

        Box(
            modifier = Modifier
                .size(8.dp)
                .clip(CircleShape)
                .background(DuitOrange.copy(alpha = dotAlpha))
        )

        Spacer(modifier = Modifier.width(8.dp))

        Text(
            text = timerLabel,
            style = MaterialTheme.typography.labelLarge,
            fontWeight = FontWeight.SemiBold,
            color = DuitTextPrimary
        )

        Spacer(modifier = Modifier.width(12.dp))

        Row(
            modifier = Modifier.weight(1f),
            horizontalArrangement = Arrangement.spacedBy(3.dp, Alignment.CenterHorizontally),
            verticalAlignment = Alignment.CenterVertically
        ) {
            val weights = listOf(0.35f, 0.6f, 0.9f, 0.5f, 1.0f, 0.7f, 0.85f, 0.45f, 0.95f, 0.6f, 0.75f, 0.4f)
            weights.forEach { w ->
                val barHeight = (5f + 17f * w * amplitude.coerceIn(0.08f, 1f)).dp
                Box(
                    modifier = Modifier
                        .width(3.dp)
                        .height(barHeight)
                        .clip(RoundedCornerShape(2.dp))
                        .background(DuitOrangeBright)
                )
            }
        }

        Spacer(modifier = Modifier.width(10.dp))

        Box(
            modifier = Modifier
                .size(36.dp)
                .clip(CircleShape)
                .background(DuitOrange)
                .clickable(onClick = onSend),
            contentAlignment = Alignment.Center
        ) {
            Icon(
                imageVector = Icons.Rounded.ArrowUpward,
                contentDescription = "Send voice note",
                tint = Color(0xFF1A0B00),
                modifier = Modifier.size(19.dp)
            )
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun AttachmentPickerSheet(
    onDismiss: () -> Unit,
    onPickPhotos: () -> Unit,
    onTakePhoto: () -> Unit,
    onPickDocuments: () -> Unit
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = DuitSurface,
        contentColor = DuitTextPrimary
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp)
        ) {
            Text(
                text = "Attach to message",
                style = MaterialTheme.typography.titleMedium,
                color = DuitTextPrimary
            )
            Text(
                text = "Send images or documents directly to DUIT.",
                style = MaterialTheme.typography.bodySmall,
                color = DuitTextMuted
            )
            Spacer(modifier = Modifier.height(2.dp))

            AttachmentOptionRow(
                icon = Icons.Rounded.PhotoLibrary,
                iconColor = DuitSky,
                title = "Photo Library",
                subtitle = "Choose up to 4 images",
                onClick = onPickPhotos
            )
            AttachmentOptionRow(
                icon = Icons.Rounded.PhotoCamera,
                iconColor = DuitOrange,
                title = "Take Photo",
                subtitle = "Snap with your camera",
                onClick = onTakePhoto
            )
            AttachmentOptionRow(
                icon = Icons.Rounded.Description,
                iconColor = DuitEmerald,
                title = "Document",
                subtitle = "PDF, Word, Excel, or text up to 8 MB",
                onClick = onPickDocuments
            )
        }
    }
}

@Composable
private fun AttachmentOptionRow(
    icon: androidx.compose.ui.graphics.vector.ImageVector,
    iconColor: Color,
    title: String,
    subtitle: String,
    onClick: () -> Unit
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(16.dp))
            .background(DuitMidnight)
            .border(0.6.dp, DuitHairline, RoundedCornerShape(16.dp))
            .clickable(onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 12.dp),
        verticalAlignment = Alignment.CenterVertically
    ) {
        Box(
            modifier = Modifier
                .size(38.dp)
                .clip(RoundedCornerShape(12.dp))
                .background(iconColor.copy(alpha = 0.16f)),
            contentAlignment = Alignment.Center
        ) {
            Icon(
                imageVector = icon,
                contentDescription = null,
                tint = iconColor,
                modifier = Modifier.size(20.dp)
            )
        }
        Spacer(modifier = Modifier.width(12.dp))
        Column(modifier = Modifier.weight(1f)) {
            Text(text = title, style = MaterialTheme.typography.titleSmall, color = DuitTextPrimary)
            Text(text = subtitle, style = MaterialTheme.typography.bodySmall, color = DuitTextMuted)
        }
    }
}

@Composable
private fun SentinelActionCard(
    card: PendingCard,
    busy: Boolean,
    onApprove: () -> Unit,
    onCancel: () -> Unit
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 14.dp, vertical = 4.dp)
            .clip(RoundedCornerShape(18.dp))
            .background(DuitSurfaceElevated)
            .border(0.75.dp, DuitHairlineStrong, RoundedCornerShape(18.dp))
            .padding(14.dp)
    ) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(
                Icons.Rounded.Shield,
                contentDescription = null,
                tint = if (card.trustTainted) DuitAmber else DuitEmerald,
                modifier = Modifier.size(18.dp)
            )
            Spacer(modifier = Modifier.width(8.dp))
            Text(
                text = card.summary.ifBlank { card.toolName },
                style = MaterialTheme.typography.labelLarge,
                fontWeight = FontWeight.SemiBold,
                color = DuitTextPrimary,
                modifier = Modifier.weight(1f)
            )
            Box(
                modifier = Modifier
                    .clip(RoundedCornerShape(8.dp))
                    .background(DuitCard)
                    .padding(horizontal = 7.dp, vertical = 2.dp)
            ) {
                Text(
                    text = card.shortCode,
                    style = MaterialTheme.typography.labelSmall,
                    color = DuitTextMuted
                )
            }
        }
        Spacer(modifier = Modifier.height(6.dp))
        Text(
            text = card.cardText,
            style = MaterialTheme.typography.bodySmall,
            color = DuitTextMuted,
            maxLines = 4,
            overflow = TextOverflow.Ellipsis
        )
        Spacer(modifier = Modifier.height(12.dp))
        Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
            OutlinedButton(
                onClick = onCancel,
                enabled = !busy,
                shape = RoundedCornerShape(20.dp),
                modifier = Modifier.weight(1f)
            ) {
                Icon(Icons.Rounded.Close, contentDescription = null, modifier = Modifier.size(16.dp))
                Spacer(modifier = Modifier.width(4.dp))
                Text("Cancel")
            }
            Button(
                onClick = onApprove,
                enabled = !busy,
                shape = RoundedCornerShape(20.dp),
                modifier = Modifier.weight(1f),
                colors = ButtonDefaults.buttonColors(
                    containerColor = DuitEmerald,
                    contentColor = Color(0xFF031F0E)
                )
            ) {
                Icon(Icons.Rounded.Check, contentDescription = null, modifier = Modifier.size(16.dp))
                Spacer(modifier = Modifier.width(4.dp))
                Text("Approve", fontWeight = FontWeight.SemiBold)
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ConnectionsTab(
    connections: List<ConnectionItem>,
    onConnect: (String) -> Unit,
    onSaveSecret: suspend (provider: String, secret: String, tier: String) -> Result<String>,
    onDisconnect: suspend (provider: String) -> Result<Unit>
) {
    val scope = rememberCoroutineScope()
    var query by remember { mutableStateOf("") }
    var activeSecretConn by remember { mutableStateOf<ConnectionItem?>(null) }
    val filtered = remember(connections, query) {
        val q = query.trim().lowercase()
        if (q.isEmpty()) {
            connections
        } else {
            connections.filter {
                it.label.lowercase().contains(q) ||
                    it.provider.lowercase().contains(q) ||
                    it.category.lowercase().contains(q) ||
                    it.description.lowercase().contains(q)
            }
        }
    }
    val connectedCount = remember(connections) { connections.count { it.connected } }
    val grouped = remember(filtered) {
        filtered.groupBy { it.category.ifBlank { "Integrations" } }
    }

    activeSecretConn?.let { targetConn ->
        ConnectSecretSheet(
            conn = targetConn,
            onDismiss = { activeSecretConn = null },
            onUseOAuth = {
                activeSecretConn = null
                onConnect(targetConn.provider)
            },
            onSave = { secret, tier ->
                onSaveSecret(targetConn.provider, secret, tier)
            },
            onDisconnect = {
                onDisconnect(targetConn.provider)
            }
        )
    }

    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)
    ) {
        item {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = "Integrations",
                        style = MaterialTheme.typography.titleMedium,
                        color = DuitTextPrimary
                    )
                    Spacer(modifier = Modifier.height(2.dp))
                    Text(
                        text = "Connect accounts so DUIT can read context and act for you.",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted
                    )
                }
                if (connections.isNotEmpty()) {
                    Box(
                        modifier = Modifier
                            .clip(RoundedCornerShape(12.dp))
                            .background(DuitEmeraldSoft)
                            .padding(horizontal = 10.dp, vertical = 4.dp)
                    ) {
                        Text(
                            text = "$connectedCount/${connections.size} active",
                            style = MaterialTheme.typography.labelSmall,
                            color = DuitEmerald
                        )
                    }
                }
            }
        }

        if (connections.size > 4) {
            item {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(16.dp))
                        .background(DuitSurface)
                        .border(0.6.dp, DuitHairline, RoundedCornerShape(16.dp))
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Search,
                        contentDescription = null,
                        tint = DuitTextMuted,
                        modifier = Modifier.size(18.dp)
                    )
                    Spacer(modifier = Modifier.width(8.dp))
                    Box(modifier = Modifier.weight(1f)) {
                        if (query.isEmpty()) {
                            Text(
                                text = "Search integrations...",
                                style = MaterialTheme.typography.bodyMedium,
                                color = DuitTextMuted
                            )
                        }
                        BasicTextField(
                            value = query,
                            onValueChange = { query = it },
                            singleLine = true,
                            textStyle = MaterialTheme.typography.bodyMedium.copy(color = DuitTextPrimary),
                            cursorBrush = SolidColor(DuitOrange),
                            modifier = Modifier.fillMaxWidth()
                        )
                    }
                }
            }
        }

        grouped.forEach { (category, items) ->
            item(key = "cat_$category") {
                Spacer(modifier = Modifier.height(4.dp))
                Text(
                    text = category.uppercase(),
                    style = MaterialTheme.typography.labelSmall,
                    color = DuitTextMuted,
                    modifier = Modifier.padding(horizontal = 2.dp)
                )
            }
            itemsIndexed(items, key = { _, c -> "conn_${c.provider}" }) { _, conn ->
                val accent = remember(conn.accentHex) { parseAccentHex(conn.accentHex, DuitEmerald) }
                val monogram = remember(conn.label, conn.provider) {
                    val words = conn.label.trim().split(Regex("\\s+")).filter { it.isNotEmpty() }
                    when {
                        words.size >= 2 -> "${words[0].first().uppercaseChar()}${words[1].first().uppercaseChar()}"
                        words.size == 1 -> words[0].take(2).uppercase()
                        else -> conn.provider.take(2).uppercase()
                    }
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(18.dp))
                        .background(DuitSurface)
                        .border(
                            width = 0.6.dp,
                            color = if (conn.connected) accent.copy(alpha = 0.35f) else DuitHairline,
                            shape = RoundedCornerShape(18.dp)
                        )
                        .padding(horizontal = 14.dp, vertical = 13.dp),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Box(
                        modifier = Modifier
                            .size(40.dp)
                            .clip(RoundedCornerShape(12.dp))
                            .background(accent.copy(alpha = 0.16f)),
                        contentAlignment = Alignment.Center
                    ) {
                        Text(
                            text = monogram,
                            style = MaterialTheme.typography.labelLarge,
                            fontWeight = FontWeight.Bold,
                            color = accent
                        )
                    }
                    Spacer(modifier = Modifier.width(12.dp))
                    Column(modifier = Modifier.weight(1f)) {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Text(
                                text = conn.label,
                                style = MaterialTheme.typography.titleSmall,
                                color = DuitTextPrimary
                            )
                            if (conn.connected) {
                                Spacer(modifier = Modifier.width(6.dp))
                                Box(
                                    modifier = Modifier
                                        .size(6.dp)
                                        .clip(CircleShape)
                                        .background(DuitEmerald)
                                )
                            }
                        }
                        val sub = conn.description.ifBlank {
                            when {
                                conn.connected -> "Connected"
                                conn.enabled -> "Ready to connect"
                                else -> "Coming soon"
                            }
                        }
                        Text(
                            text = sub,
                            style = MaterialTheme.typography.bodySmall,
                            color = DuitTextMuted,
                            maxLines = 2,
                            overflow = TextOverflow.Ellipsis
                        )
                    }
                    Spacer(modifier = Modifier.width(10.dp))
                    Button(
                        onClick = {
                            if (conn.authMode == "secret" || conn.authMode == "oauth_or_token") {
                                activeSecretConn = conn
                            } else {
                                onConnect(conn.provider)
                            }
                        },
                        enabled = conn.enabled,
                        shape = RoundedCornerShape(18.dp),
                        contentPadding = PaddingValues(horizontal = 14.dp, vertical = 6.dp),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = if (conn.connected) DuitCard else Color.White,
                            contentColor = if (conn.connected) DuitTextPrimary else Color.Black,
                            disabledContainerColor = DuitCard,
                            disabledContentColor = DuitTextMuted
                        )
                    ) {
                        val btnLabel = when {
                            conn.connected && (conn.authMode == "secret" || conn.authMode == "oauth_or_token") -> "Manage"
                            conn.connected -> "Reconnect"
                            conn.enabled -> "Connect"
                            else -> "Soon"
                        }
                        Text(
                            text = btnLabel,
                            style = MaterialTheme.typography.labelLarge
                        )
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ConnectSecretSheet(
    conn: ConnectionItem,
    onDismiss: () -> Unit,
    onUseOAuth: () -> Unit,
    onSave: suspend (secret: String, tier: String) -> Result<String>,
    onDisconnect: suspend () -> Result<Unit>
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    var secret by remember { mutableStateOf("") }
    var showSecret by remember { mutableStateOf(false) }
    var selectedTier by remember { mutableStateOf("balanced") }
    var busy by remember { mutableStateOf(false) }
    var errorMsg by remember { mutableStateOf<String?>(null) }

    ModalBottomSheet(
        onDismissRequest = { if (!busy) onDismiss() },
        sheetState = sheetState,
        containerColor = DuitSurface,
        contentColor = DuitTextPrimary
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp)
        ) {
            Text(
                text = if (conn.connected) "Manage ${conn.label}" else "Connect ${conn.label}",
                style = MaterialTheme.typography.titleMedium,
                color = DuitTextPrimary
            )
            if (conn.setupHint.isNotBlank()) {
                Text(
                    text = conn.setupHint,
                    style = MaterialTheme.typography.bodySmall,
                    color = DuitTextMuted
                )
            }

            if (conn.setupUrl.isNotBlank()) {
                Row(
                    modifier = Modifier
                        .clip(RoundedCornerShape(12.dp))
                        .background(DuitCard)
                        .border(0.6.dp, DuitHairline, RoundedCornerShape(12.dp))
                        .clickable { openOAuthCustomTab(context, conn.setupUrl) }
                        .padding(horizontal = 12.dp, vertical = 8.dp),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Icon(
                        imageVector = Icons.AutoMirrored.Rounded.OpenInNew,
                        contentDescription = null,
                        tint = DuitSky,
                        modifier = Modifier.size(15.dp)
                    )
                    Spacer(modifier = Modifier.width(6.dp))
                    Text(
                        text = "Get ${conn.label} Key / Token",
                        style = MaterialTheme.typography.labelLarge,
                        color = DuitSky
                    )
                }
            }

            OutlinedTextField(
                value = secret,
                onValueChange = {
                    secret = it
                    errorMsg = null
                },
                label = { Text(if (conn.connected) "New Token / API Key" else "Token / API Key") },
                placeholder = {
                    if (conn.keyPlaceholder.isNotBlank()) {
                        Text(conn.keyPlaceholder, color = DuitTextMuted)
                    }
                },
                singleLine = true,
                shape = RoundedCornerShape(14.dp),
                visualTransformation = if (showSecret) VisualTransformation.None else PasswordVisualTransformation(),
                trailingIcon = {
                    IconButton(onClick = { showSecret = !showSecret }) {
                        Icon(
                            imageVector = if (showSecret) Icons.Rounded.VisibilityOff else Icons.Rounded.Visibility,
                            contentDescription = "Toggle key visibility",
                            tint = DuitTextMuted
                        )
                    }
                },
                colors = OutlinedTextFieldDefaults.colors(
                    focusedContainerColor = DuitMidnight,
                    unfocusedContainerColor = DuitMidnight,
                    focusedBorderColor = DuitOrange.copy(alpha = 0.7f),
                    unfocusedBorderColor = DuitHairline,
                    focusedTextColor = DuitTextPrimary,
                    unfocusedTextColor = DuitTextPrimary
                ),
                modifier = Modifier.fillMaxWidth()
            )

            if (conn.supportsTier) {
                Text(
                    text = "Cost-efficiency mode",
                    style = MaterialTheme.typography.labelLarge,
                    color = DuitTextSecondary
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp)
                ) {
                    listOf(
                        "economy" to "Economy",
                        "balanced" to "Balanced",
                        "max" to "Max"
                    ).forEach { (id, title) ->
                        val active = selectedTier == id
                        Box(
                            modifier = Modifier
                                .weight(1f)
                                .clip(RoundedCornerShape(12.dp))
                                .background(if (active) DuitOrangeSoft else DuitMidnight)
                                .border(
                                    width = 0.75.dp,
                                    color = if (active) DuitOrange else DuitHairline,
                                    shape = RoundedCornerShape(12.dp)
                                )
                                .clickable(enabled = !busy) { selectedTier = id }
                                .padding(vertical = 9.dp),
                            contentAlignment = Alignment.Center
                        ) {
                            Text(
                                text = title,
                                style = MaterialTheme.typography.labelLarge,
                                color = if (active) DuitOrange else DuitTextMuted
                            )
                        }
                    }
                }
            }

            if (!errorMsg.isNullOrBlank()) {
                Text(
                    text = errorMsg.orEmpty(),
                    style = MaterialTheme.typography.bodySmall,
                    color = DuitDanger
                )
            }

            Button(
                onClick = {
                    if (secret.isBlank()) {
                        errorMsg = "Please enter your token or key first."
                        return@Button
                    }
                    scope.launch {
                        busy = true
                        errorMsg = null
                        onSave(secret.trim(), selectedTier)
                            .onSuccess {
                                busy = false
                                onDismiss()
                            }
                            .onFailure { err ->
                                busy = false
                                errorMsg = err.message ?: "Verification failed"
                            }
                    }
                },
                enabled = !busy && secret.isNotBlank(),
                shape = RoundedCornerShape(18.dp),
                colors = ButtonDefaults.buttonColors(
                    containerColor = DuitOrange,
                    contentColor = Color(0xFF1A0B00),
                    disabledContainerColor = DuitCard,
                    disabledContentColor = DuitTextMuted
                ),
                modifier = Modifier
                    .fillMaxWidth()
                    .height(48.dp)
            ) {
                if (busy) {
                    CircularProgressIndicator(
                        modifier = Modifier.size(18.dp),
                        strokeWidth = 2.dp,
                        color = Color(0xFF1A0B00)
                    )
                } else {
                    Text("Verify & Connect", fontWeight = FontWeight.SemiBold)
                }
            }

            if (conn.authMode == "oauth_or_token") {
                OutlinedButton(
                    onClick = onUseOAuth,
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Text("Or connect via Browser OAuth")
                }
            }

            if (conn.connected) {
                OutlinedButton(
                    onClick = {
                        scope.launch {
                            busy = true
                            onDisconnect()
                                .onSuccess {
                                    busy = false
                                    onDismiss()
                                }
                                .onFailure { err ->
                                    busy = false
                                    errorMsg = err.message ?: "Could not disconnect"
                                }
                        }
                    },
                    enabled = !busy,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Text("Disconnect ${conn.label}", color = DuitDanger)
                }
            }
        }
    }
}

private fun parseAccentHex(hex: String, fallback: Color): Color {
    return runCatching {
        Color(AndroidColor.parseColor(hex.trim()))
    }.getOrDefault(fallback)
}

@Composable
private fun ScheduleTab(
    pendingActions: List<PendingCard>,
    tasks: List<TaskItem>,
    jobs: List<JobItem>,
    onConfirmCard: (String, Boolean) -> Unit
) {
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(10.dp)
    ) {
        if (pendingActions.isNotEmpty()) {
            item {
                Text(
                    text = "Pending Approvals",
                    style = MaterialTheme.typography.titleMedium,
                    color = DuitTextPrimary
                )
            }
            itemsIndexed(pendingActions) { _, card ->
                SentinelActionCard(
                    card = card,
                    busy = false,
                    onApprove = { onConfirmCard(card.shortCode, true) },
                    onCancel = { onConfirmCard(card.shortCode, false) }
                )
            }
        }

        item {
            Text(
                text = "Automations (${jobs.size})",
                style = MaterialTheme.typography.titleMedium,
                color = DuitTextPrimary
            )
        }
        if (jobs.isEmpty()) {
            item {
                Text(
                    text = "No active automations yet.",
                    style = MaterialTheme.typography.bodySmall,
                    color = DuitTextMuted
                )
            }
        } else {
            itemsIndexed(jobs) { _, job ->
                val modeLabel = if (job.autoExecute) "Automatic" else "Asks first"
                val cadenceLabel = job.repeatRule.ifBlank { "One-time" }
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(16.dp))
                        .background(DuitSurface)
                        .border(0.6.dp, DuitHairline, RoundedCornerShape(16.dp))
                        .padding(14.dp)
                ) {
                    Text(
                        text = job.title,
                        style = MaterialTheme.typography.titleSmall,
                        color = DuitTextPrimary
                    )
                    Spacer(modifier = Modifier.height(3.dp))
                    Text(
                        text = "${job.status.replaceFirstChar { it.uppercase() }} • $cadenceLabel • $modeLabel",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitEmerald
                    )
                }
            }
        }

        item {
            Spacer(modifier = Modifier.height(6.dp))
            Text(
                text = "Reminders (${tasks.size})",
                style = MaterialTheme.typography.titleMedium,
                color = DuitTextPrimary
            )
        }
        if (tasks.isEmpty()) {
            item {
                Text(
                    text = "No scheduled reminders yet.",
                    style = MaterialTheme.typography.bodySmall,
                    color = DuitTextMuted
                )
            }
        } else {
            itemsIndexed(tasks) { _, t ->
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(16.dp))
                        .background(DuitSurface)
                        .border(0.6.dp, DuitHairline, RoundedCornerShape(16.dp))
                        .padding(14.dp)
                ) {
                    Text(
                        text = t.title,
                        style = MaterialTheme.typography.titleSmall,
                        color = DuitTextPrimary
                    )
                    Spacer(modifier = Modifier.height(3.dp))
                    Text(
                        text = "${t.status} • ${t.dueAt}",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SettingsSheet(
    state: DuitMainUiState,
    onDismiss: () -> Unit,
    onUpdateAppPrefs: (AppPreferences) -> Unit,
    onUpdateBaseUrl: (String) -> Unit,
    onOpenApps: () -> Unit,
    onClearCacheAndReload: () -> Unit,
    onLogout: () -> Unit,
    onDeleteAccount: suspend () -> Result<Unit>
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    val context = LocalContext.current
    val sheetScope = rememberCoroutineScope()
    val prefs = remember(context) { SessionPrefs(context) }
    var serverDraft by remember(state.baseUrl) { mutableStateOf(state.baseUrl) }
    var showAdvanced by remember { mutableStateOf(false) }
    var autostartDismissed by remember { mutableStateOf(prefs.isAutostartTipDismissed()) }
    var showDeleteDialog by remember { mutableStateOf(false) }
    var deleteConfirmInput by remember { mutableStateOf("") }
    var deletingAccount by remember { mutableStateOf(false) }
    var deleteError by remember { mutableStateOf<String?>(null) }
    val switchColors = SwitchDefaults.colors(
        checkedThumbColor = Color.Black,
        checkedTrackColor = DuitEmerald,
        uncheckedThumbColor = DuitTextMuted,
        uncheckedTrackColor = DuitCard
    )

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = DuitSurface,
        contentColor = DuitTextPrimary
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 20.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp)
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                DuitMascotAvatar(size = 38.dp)
                Spacer(modifier = Modifier.width(12.dp))
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = "Settings",
                        style = MaterialTheme.typography.titleMedium,
                        color = DuitTextPrimary
                    )
                    Text(
                        text = "Account ${state.userId.ifBlank { "paired" }} • v${BuildConfig.VERSION_NAME}",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted
                    )
                }
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(12.dp))
                        .background(if (state.whatsappConnected) DuitEmeraldSoft else DuitOrangeSoft)
                        .padding(horizontal = 10.dp, vertical = 4.dp)
                ) {
                    Text(
                        text = if (state.whatsappConnected) "WhatsApp Synced" else "Online",
                        style = MaterialTheme.typography.labelSmall,
                        color = if (state.whatsappConnected) DuitEmerald else DuitOrange
                    )
                }
            }

            // Preferences Card
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(18.dp))
                    .background(DuitMidnight)
                    .border(0.6.dp, DuitHairline, RoundedCornerShape(18.dp))
                    .padding(horizontal = 16.dp, vertical = 6.dp)
            ) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text("Haptic feedback", style = MaterialTheme.typography.bodyMedium, color = DuitTextPrimary)
                        Text("Tactile tap on send & approvals", style = MaterialTheme.typography.bodySmall, color = DuitTextMuted)
                    }
                    Switch(
                        checked = state.appPrefs.hapticsEnabled,
                        onCheckedChange = { onUpdateAppPrefs(state.appPrefs.copy(hapticsEnabled = it)) },
                        colors = switchColors
                    )
                }
                HorizontalDivider(thickness = 0.5.dp, color = DuitHairline)
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Column(modifier = Modifier.weight(1f)) {
                        Text("Smooth text glide", style = MaterialTheme.typography.bodyMedium, color = DuitTextPrimary)
                        Text("Off = instant message appearance", style = MaterialTheme.typography.bodySmall, color = DuitTextMuted)
                    }
                    Switch(
                        checked = state.appPrefs.typewriterEnabled,
                        onCheckedChange = { onUpdateAppPrefs(state.appPrefs.copy(typewriterEnabled = it)) },
                        colors = switchColors
                    )
                }
            }

            // Quick Actions
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp), modifier = Modifier.fillMaxWidth()) {
                OutlinedButton(
                    onClick = onOpenApps,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f)
                ) {
                    Icon(Icons.Rounded.Hub, contentDescription = null, modifier = Modifier.size(16.dp))
                    Spacer(modifier = Modifier.width(6.dp))
                    Text("Integrations", maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
                OutlinedButton(
                    onClick = onClearCacheAndReload,
                    shape = RoundedCornerShape(16.dp),
                    modifier = Modifier.weight(1f)
                ) {
                    Icon(Icons.Rounded.DeleteSweep, contentDescription = null, modifier = Modifier.size(16.dp))
                    Spacer(modifier = Modifier.width(6.dp))
                    Text("Sync Chat", maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }

            // Collapsible Advanced Server Settings (hidden from consumer view by default)
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(16.dp))
                    .background(DuitMidnight)
                    .border(0.6.dp, DuitHairline, RoundedCornerShape(16.dp))
                    .padding(horizontal = 14.dp, vertical = 10.dp)
            ) {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable { showAdvanced = !showAdvanced },
                    verticalAlignment = Alignment.CenterVertically
                ) {
                    Text(
                        text = "Advanced connection",
                        style = MaterialTheme.typography.labelLarge,
                        color = DuitTextMuted,
                        modifier = Modifier.weight(1f)
                    )
                    Icon(
                        imageVector = if (showAdvanced) Icons.Rounded.KeyboardArrowUp else Icons.Rounded.KeyboardArrowDown,
                        contentDescription = null,
                        tint = DuitTextMuted,
                        modifier = Modifier.size(18.dp)
                    )
                }
                AnimatedVisibility(visible = showAdvanced) {
                    Column(
                        modifier = Modifier.padding(top = 10.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        OutlinedTextField(
                            value = serverDraft,
                            onValueChange = { serverDraft = it },
                            label = { Text("Server Endpoint") },
                            singleLine = true,
                            shape = RoundedCornerShape(14.dp),
                            colors = OutlinedTextFieldDefaults.colors(
                                focusedContainerColor = DuitSurface,
                                unfocusedContainerColor = DuitSurface,
                                focusedBorderColor = DuitOrange.copy(alpha = 0.7f),
                                unfocusedBorderColor = DuitHairline,
                                focusedTextColor = DuitTextPrimary,
                                unfocusedTextColor = DuitTextPrimary
                            ),
                            modifier = Modifier.fillMaxWidth()
                        )
                        if (serverDraft.trim().trimEnd('/') != state.baseUrl.trim().trimEnd('/') && serverDraft.isNotBlank()) {
                            Button(
                                onClick = { onUpdateBaseUrl(serverDraft.trim().trimEnd('/')) },
                                shape = RoundedCornerShape(14.dp),
                                colors = ButtonDefaults.buttonColors(containerColor = DuitOrange, contentColor = Color(0xFF1A0B00)),
                                modifier = Modifier.fillMaxWidth()
                            ) {
                                Text("Save Server URL")
                            }
                        }
                    }
                }
            }

            if (!autostartDismissed) {
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(16.dp))
                        .background(DuitOrangeSoft)
                        .border(0.6.dp, DuitOrange.copy(alpha = 0.35f), RoundedCornerShape(16.dp))
                        .padding(horizontal = 14.dp, vertical = 10.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp)
                ) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Text(
                            text = "Keep Exact Alarms Reliable",
                            style = MaterialTheme.typography.titleSmall,
                            color = DuitTextPrimary,
                            modifier = Modifier.weight(1f)
                        )
                        TextButton(
                            onClick = {
                                prefs.setAutostartTipDismissed()
                                autostartDismissed = true
                            },
                            contentPadding = PaddingValues(horizontal = 8.dp, vertical = 2.dp)
                        ) {
                            Text("Got it", color = DuitOrange, style = MaterialTheme.typography.labelSmall)
                        }
                    }
                    Text(
                        text = "Reminders run as exact on-device alarms even offline. On Vivo/OriginOS phones, enable Autostart for DUIT in system settings so alarms survive reboots cleanly.",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted
                    )
                }
            }

            // Sign Out
            Button(
                onClick = onLogout,
                shape = RoundedCornerShape(22.dp),
                colors = ButtonDefaults.buttonColors(
                    containerColor = DuitDanger.copy(alpha = 0.16f),
                    contentColor = DuitDanger
                ),
                modifier = Modifier
                    .fillMaxWidth()
                    .height(48.dp)
            ) {
                Icon(Icons.AutoMirrored.Rounded.Logout, contentDescription = null, modifier = Modifier.size(18.dp))
                Spacer(modifier = Modifier.width(8.dp))
                Text("Sign Out", fontWeight = FontWeight.SemiBold)
            }

            // Permanent Account Deletion (Google Play policy)
            OutlinedButton(
                onClick = {
                    deleteConfirmInput = ""
                    deleteError = null
                    showDeleteDialog = true
                },
                shape = RoundedCornerShape(22.dp),
                border = BorderStroke(0.8.dp, DuitDanger.copy(alpha = 0.45f)),
                colors = ButtonDefaults.outlinedButtonColors(contentColor = DuitDanger),
                modifier = Modifier
                    .fillMaxWidth()
                    .height(46.dp)
            ) {
                Text("Delete Account", fontWeight = FontWeight.Medium)
            }
        }
    }

    if (showDeleteDialog) {
        val readyToDelete = deleteConfirmInput.trim() == "DELETE"
        AlertDialog(
            onDismissRequest = { if (!deletingAccount) showDeleteDialog = false },
            containerColor = DuitSurface,
            titleContentColor = DuitTextPrimary,
            textContentColor = DuitTextPrimary,
            title = { Text("Delete Account Permanently?") },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                    Text(
                        text = "This permanently deletes your DUIT profile, memories, commitments, tasks, action history, and connected app tokens from our servers. Type DELETE below to confirm.",
                        style = MaterialTheme.typography.bodySmall,
                        color = DuitTextMuted
                    )
                    OutlinedTextField(
                        value = deleteConfirmInput,
                        onValueChange = { deleteConfirmInput = it },
                        singleLine = true,
                        label = { Text("Type DELETE to confirm") },
                        enabled = !deletingAccount,
                        shape = RoundedCornerShape(12.dp),
                        colors = OutlinedTextFieldDefaults.colors(
                            focusedContainerColor = DuitMidnight,
                            unfocusedContainerColor = DuitMidnight,
                            focusedBorderColor = DuitDanger,
                            unfocusedBorderColor = DuitHairline,
                            focusedTextColor = DuitTextPrimary,
                            unfocusedTextColor = DuitTextPrimary
                        ),
                        modifier = Modifier.fillMaxWidth()
                    )
                    if (!deleteError.isNullOrBlank()) {
                        Text(
                            text = deleteError!!,
                            style = MaterialTheme.typography.bodySmall,
                            color = DuitDanger
                        )
                    }
                }
            },
            confirmButton = {
                Button(
                    onClick = {
                        deletingAccount = true
                        deleteError = null
                        sheetScope.launch {
                            onDeleteAccount()
                                .onSuccess {
                                    deletingAccount = false
                                    showDeleteDialog = false
                                }
                                .onFailure { err ->
                                    deletingAccount = false
                                    deleteError = err.message ?: "Account deletion failed"
                                }
                        }
                    },
                    enabled = readyToDelete && !deletingAccount,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = DuitDanger,
                        contentColor = Color.White
                    )
                ) {
                    Text(if (deletingAccount) "Deleting..." else "Delete Permanently")
                }
            },
            dismissButton = {
                TextButton(
                    onClick = { showDeleteDialog = false },
                    enabled = !deletingAccount
                ) {
                    Text("Cancel", color = DuitTextMuted)
                }
            }
        )
    }
}

fun openOAuthCustomTab(context: android.content.Context, url: String) {
    val intent = CustomTabsIntent.Builder().build()
    intent.launchUrl(context, Uri.parse(url))
}
