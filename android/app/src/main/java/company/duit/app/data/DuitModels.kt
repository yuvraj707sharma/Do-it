package company.duit.app.data

data class LoginResponse(
    val token: String,
    val userId: String,
    val expiresAt: String,
    val baseUrl: String
)

data class PendingCard(
    val shortCode: String,
    val toolName: String,
    val summary: String,
    val cardText: String,
    val trustTainted: Boolean,
    val expiresAt: Long
)

data class TurnItem(
    val role: String,
    val content: String,
    val bubbles: List<String>,
    val reaction: String
)

data class ConnectionItem(
    val provider: String,
    val label: String,
    val connected: Boolean,
    val enabled: Boolean,
    val description: String = "",
    val category: String = "Integrations",
    val accentHex: String = "#1ECA60",
    val authMode: String = "oauth",
    val setupHint: String = "",
    val setupUrl: String = "",
    val keyPlaceholder: String = "",
    val supportsTier: Boolean = false
)

data class DocumentAttachmentInput(
    val name: String,
    val dataB64: String
)

data class ChatSendPayload(
    val message: String,
    val imagesB64: List<String> = emptyList(),
    val documents: List<DocumentAttachmentInput> = emptyList(),
    val audioB64: String? = null,
    val audioSeconds: Int = 0,
    val displayText: String = message
)

data class TaskItem(
    val id: String,
    val title: String,
    val status: String,
    val repeatRule: String,
    val dueAt: String
)

data class JobItem(
    val id: String,
    val title: String,
    val status: String,
    val repeatRule: String,
    val autoExecute: Boolean,
    val nextRunAt: String
)

data class MobileNotificationItem(
    val id: String,
    val title: String,
    val body: String,
    val category: String = "alert",
    val priority: String = "high",
    val actionHint: String = "",
    val createdAt: String = ""
)

data class StateResponse(
    val userId: String,
    val whatsappConnected: Boolean,
    val turns: List<TurnItem>,
    val pendingActions: List<PendingCard>,
    val connections: List<ConnectionItem>,
    val tasks: List<TaskItem>,
    val jobs: List<JobItem>,
    val unreadNotifications: List<MobileNotificationItem> = emptyList()
)

data class ClientActionItem(
    val type: String,
    val url: String = "",
    val goal: String = "",
    val webSessionId: String = ""
)

data class ScheduleAlarmItem(
    val id: String,
    val commitmentId: String = "",
    val taskId: String = "",
    val title: String,
    val body: String = "",
    val fireAtEpochMs: Long,
    val action: String = "upsert"
)

data class NotificationsSyncResponse(
    val notifications: List<MobileNotificationItem> = emptyList(),
    val scheduleDelta: List<ScheduleAlarmItem> = emptyList(),
    val cursor: String = ""
)

data class ChatResponse(
    val handled: Boolean,
    val reply: String,
    val bubbles: List<String>,
    val reaction: String,
    val pendingActions: List<PendingCard>,
    val transcript: String = "",
    val clientActions: List<ClientActionItem> = emptyList(),
    val schedule: List<ScheduleAlarmItem> = emptyList()
)

data class ConnectResponse(
    val provider: String,
    val url: String
)

data class DomElementItem(
    val id: Int,
    val tag: String,
    val type: String,
    val role: String,
    val label: String,
    val value: String,
    val x: Int,
    val y: Int,
    val w: Int,
    val h: Int,
    val disabled: Boolean,
    val checked: Boolean
)

data class DomSnapshot(
    val url: String,
    val title: String,
    val pageText: String,
    val elements: List<DomElementItem>,
    val hazards: List<String>
)

data class WebAgentDecision(
    val action: String,
    val elementId: Int,
    val text: String,
    val submit: Boolean,
    val direction: String,
    val url: String,
    val thought: String,
    val reason: String,
    val summary: String,
    val mode: String
)
