package company.duit.app.data

import company.duit.app.engine.DomAgentBridge
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import okhttp3.ConnectionPool
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedReader
import java.io.IOException
import java.util.concurrent.TimeUnit

class DuitApiClient(
    private val http: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(115, TimeUnit.SECONDS)
        .writeTimeout(35, TimeUnit.SECONDS)
        .callTimeout(120, TimeUnit.SECONDS)
        .pingInterval(20, TimeUnit.SECONDS)
        .connectionPool(ConnectionPool(5, 5, TimeUnit.MINUTES))
        .build()
) {
    private val jsonMedia = "application/json; charset=utf-8".toMediaType()

    @Volatile
    private var streamEndpointSupported: Boolean = true

    suspend fun login(baseUrl: String, secret: String, phone: String): Result<LoginResponse> =
        withContext(Dispatchers.IO) {
            runCatching {
                val cleanBase = baseUrl.trim().trimEnd('/')
                val body = JSONObject()
                    .put("secret", secret.trim())
                    .put("phone", phone.trim())
                    .toString()
                    .toRequestBody(jsonMedia)
                val req = Request.Builder()
                    .url("$cleanBase/api/mobile/auth/login")
                    .post(body)
                    .build()
                val raw = executeJson(req)
                LoginResponse(
                    token = raw.getString("token"),
                    userId = raw.getString("user_id"),
                    expiresAt = raw.optString("expires_at"),
                    baseUrl = raw.optString("base_url", cleanBase)
                )
            }
        }

    suspend fun fetchStateWithRaw(baseUrl: String, token: String): Result<Pair<StateResponse, String>> =
        withContext(Dispatchers.IO) {
            runCatching {
                val cleanBase = baseUrl.trim().trimEnd('/')
                val req = Request.Builder()
                    .url("$cleanBase/api/mobile/state")
                    .header("Authorization", "Bearer $token")
                    .get()
                    .build()
                var lastErr: Exception? = null
                for (attempt in 0..1) {
                    try {
                        http.newCall(req).execute().use { resp ->
                            val text = resp.body?.string().orEmpty()
                            if (resp.code in listOf(502, 503, 504) && attempt == 0) {
                                lastErr = IOException(formatHttpError(resp.code, text))
                                return@use
                            }
                            if (!resp.isSuccessful) {
                                throw IOException(formatHttpError(resp.code, text))
                            }
                            val raw = if (text.isBlank()) JSONObject() else JSONObject(text)
                            return@runCatching parseStateJson(raw) to text
                        }
                    } catch (e: IOException) {
                        lastErr = e
                        if (attempt == 1) throw e
                    }
                    Thread.sleep(450L)
                }
                throw lastErr ?: IOException("Failed to fetch state")
            }
        }

    fun parseCachedState(rawJson: String): StateResponse? =
        runCatching { parseStateJson(JSONObject(rawJson)) }.getOrNull()

    private fun parseStateJson(raw: JSONObject): StateResponse =
        StateResponse(
            userId = raw.optString("user_id"),
            whatsappConnected = raw.optBoolean("whatsapp_connected", false),
            turns = parseTurns(raw.optJSONArray("turns")),
            pendingActions = parsePendingCards(raw.optJSONArray("pending_actions")),
            connections = parseConnections(raw.optJSONArray("connections")),
            tasks = parseTasks(raw.optJSONArray("tasks")),
            jobs = parseJobs(raw.optJSONArray("jobs")),
            unreadNotifications = parseNotifications(raw.optJSONArray("unread_notifications"))
        )

    suspend fun streamChat(
        baseUrl: String,
        token: String,
        message: String,
        imagesB64: List<String> = emptyList(),
        audioB64: String? = null,
        audioSeconds: Int = 0,
        documents: List<DocumentAttachmentInput> = emptyList(),
        onStatus: (phase: String, label: String) -> Unit = { _, _ -> }
    ): Result<ChatResponse> = withContext(Dispatchers.IO) {
        runCatching {
            if (!streamEndpointSupported) {
                return@runCatching sendChat(
                    baseUrl = baseUrl,
                    token = token,
                    message = message,
                    imagesB64 = imagesB64,
                    audioB64 = audioB64,
                    audioSeconds = audioSeconds,
                    documents = documents
                ).getOrThrow()
            }
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = buildChatPayload(message, imagesB64, audioB64, audioSeconds, documents)
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/chat/stream")
                .header("Authorization", "Bearer $token")
                .header("Accept", "text/event-stream")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()

            http.newCall(req).execute().use { resp ->
                if (!resp.isSuccessful) {
                    val errText = resp.body?.string().orEmpty()
                    // Fallback gracefully if an older relay lacks /chat/stream, and avoid 404 retry lag on next turns
                    if (resp.code == 404 || resp.code == 405) {
                        streamEndpointSupported = false
                        return@runCatching sendChat(
                            baseUrl = baseUrl,
                            token = token,
                            message = message,
                            imagesB64 = imagesB64,
                            audioB64 = audioB64,
                            audioSeconds = audioSeconds,
                            documents = documents
                        ).getOrThrow()
                    }
                    throw IOException(formatHttpError(resp.code, errText))
                }

                val ctype = resp.header("Content-Type").orEmpty()
                if (!ctype.contains("text/event-stream", ignoreCase = true)) {
                    val raw = JSONObject(resp.body?.string().orEmpty())
                    return@runCatching parseChatResponse(raw)
                }

                val reader: BufferedReader = resp.body?.charStream()?.buffered()
                    ?: throw IOException("Empty response stream")
                var currentEvent = ""
                val dataBuf = StringBuilder()
                var finalResponse: ChatResponse? = null

                fun popEvent(): Pair<String, JSONObject>? {
                    if (dataBuf.isEmpty()) {
                        currentEvent = ""
                        return null
                    }
                    val dataStr = dataBuf.toString().trim()
                    dataBuf.setLength(0)
                    val ev = currentEvent
                    currentEvent = ""
                    val obj = runCatching { JSONObject(dataStr) }.getOrNull() ?: return null
                    return ev to obj
                }

                suspend fun handleEvent(evObj: Pair<String, JSONObject>?) {
                    val (ev, obj) = evObj ?: return
                    when (ev) {
                        "status" -> {
                            val phase = obj.optString("phase", "typing")
                            val label = obj.optString("label", "Typing")
                            withContext(Dispatchers.Main) {
                                onStatus(phase, label)
                            }
                        }
                        "done" -> {
                            finalResponse = parseChatResponse(obj)
                        }
                    }
                }

                while (true) {
                    val line = reader.readLine() ?: break
                    if (line.isEmpty()) {
                        handleEvent(popEvent())
                        if (finalResponse != null) break
                        continue
                    }
                    if (line.startsWith(":")) continue
                    if (line.startsWith("event:")) {
                        currentEvent = line.removePrefix("event:").trim()
                    } else if (line.startsWith("data:")) {
                        if (dataBuf.isNotEmpty()) dataBuf.append('\n')
                        dataBuf.append(line.removePrefix("data:").trim())
                    }
                }
                handleEvent(popEvent())
                finalResponse ?: throw IOException("Stream closed before completion")
            }
        }
    }

    suspend fun sendChat(
        baseUrl: String,
        token: String,
        message: String,
        imagesB64: List<String> = emptyList(),
        audioB64: String? = null,
        audioSeconds: Int = 0,
        documents: List<DocumentAttachmentInput> = emptyList()
    ): Result<ChatResponse> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = buildChatPayload(message, imagesB64, audioB64, audioSeconds, documents)
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/chat")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            parseChatResponse(executeJson(req))
        }
    }

    private fun buildChatPayload(
        message: String,
        imagesB64: List<String>,
        audioB64: String?,
        audioSeconds: Int,
        documents: List<DocumentAttachmentInput>
    ): JSONObject {
        val payload = JSONObject().put("message", message)
        if (imagesB64.isNotEmpty()) {
            payload.put("images_b64", JSONArray(imagesB64))
        }
        if (!audioB64.isNullOrBlank()) {
            payload.put("audio_b64", audioB64)
            if (audioSeconds > 0) {
                payload.put("audio_seconds", audioSeconds)
            }
        }
        if (documents.isNotEmpty()) {
            val docsArr = JSONArray()
            for (doc in documents) {
                docsArr.put(
                    JSONObject()
                        .put("name", doc.name)
                        .put("data_b64", doc.dataB64)
                )
            }
            payload.put("documents", docsArr)
        }
        return payload
    }

    suspend fun confirmAction(
        baseUrl: String,
        token: String,
        shortCode: String,
        approve: Boolean
    ): Result<ChatResponse> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = JSONObject()
                .put("short_code", shortCode)
                .put("decision", if (approve) "approve" else "cancel")
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/confirm")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            parseChatResponse(executeJson(req))
        }
    }

    suspend fun createConnectUrl(
        baseUrl: String,
        token: String,
        provider: String
    ): Result<ConnectResponse> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = JSONObject().put("provider", provider)
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/connect")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            val raw = executeJson(req)
            ConnectResponse(
                provider = raw.optString("provider", provider),
                url = raw.getString("url")
            )
        }
    }

    suspend fun saveConnectorSecret(
        baseUrl: String,
        token: String,
        provider: String,
        secret: String,
        tier: String = "balanced"
    ): Result<String> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = JSONObject()
                .put("provider", provider)
                .put("secret", secret.trim())
                .put("tier", tier)
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/connect/secret")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            val raw = executeJson(req)
            raw.optString("account_label", "Connected")
        }
    }

    suspend fun disconnectProvider(
        baseUrl: String,
        token: String,
        provider: String
    ): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = JSONObject().put("provider", provider)
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/disconnect")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            executeJson(req)
            Unit
        }
    }

    suspend fun planWebAgentStep(
        baseUrl: String,
        token: String,
        goal: String,
        step: Int,
        snapshot: DomSnapshot,
        history: List<String>,
        screenshotB64: String? = null
    ): Result<WebAgentDecision> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = DomAgentBridge.buildWebStepPayload(
                goal = goal,
                step = step,
                snapshot = snapshot,
                history = history,
                screenshotB64 = screenshotB64
            )

            val req = Request.Builder()
                .url("$cleanBase/api/mobile/web/step")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            val raw = executeJson(req)
            WebAgentDecision(
                action = raw.optString("action", "pause_hitl"),
                elementId = raw.optInt("element_id", 0),
                text = raw.optString("text"),
                submit = raw.optBoolean("submit", false),
                direction = raw.optString("direction", "down"),
                url = raw.optString("url"),
                thought = raw.optString("thought"),
                reason = raw.optString("reason"),
                summary = raw.optString("summary"),
                mode = raw.optString("mode", "js_dom")
            )
        }
    }

    private fun parseClientActions(arr: JSONArray?): List<ClientActionItem> {
        if (arr == null) return emptyList()
        val out = mutableListOf<ClientActionItem>()
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val t = o.optString("type")
            if (t.isNotBlank()) {
                out.add(
                    ClientActionItem(
                        type = t,
                        url = o.optString("url"),
                        goal = o.optString("goal"),
                        webSessionId = o.optString("web_session_id")
                    )
                )
            }
        }
        return out
    }

    private fun parseChatResponse(raw: JSONObject): ChatResponse = ChatResponse(
        handled = raw.optBoolean("handled", true),
        reply = raw.optString("reply"),
        bubbles = parseStringArray(raw.optJSONArray("bubbles")),
        reaction = raw.optString("reaction"),
        pendingActions = parsePendingCards(raw.optJSONArray("pending_actions")),
        transcript = raw.optString("transcript"),
        clientActions = parseClientActions(raw.optJSONArray("client_actions")),
        schedule = parseScheduleItems(raw.optJSONArray("schedule"))
    )

    internal fun parseScheduleItems(arr: JSONArray?): List<ScheduleAlarmItem> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val o = arr.optJSONObject(i) ?: continue
                val id = o.optString("id")
                val title = o.optString("title")
                val fireMs = o.optLong("fire_at_epoch_ms", 0L)
                if (id.isBlank() || title.isBlank() || fireMs <= 0L) continue
                add(
                    ScheduleAlarmItem(
                        id = id,
                        commitmentId = o.optString("commitment_id"),
                        taskId = o.optString("task_id"),
                        title = title,
                        body = o.optString("body"),
                        fireAtEpochMs = fireMs,
                        action = o.optString("action", "upsert")
                    )
                )
            }
        }
    }

    suspend fun deleteAccount(
        baseUrl: String,
        token: String
    ): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/account/delete")
                .header("Authorization", "Bearer $token")
                .post("{}".toRequestBody(jsonMedia))
                .build()
            executeJson(req)
            Unit
        }
    }

    private fun formatHttpError(code: Int, body: String): String {
        val jsonErr = runCatching { JSONObject(body).optString("error") }.getOrNull()
            ?.takeIf { it.isNotBlank() }
        if (jsonErr != null) return jsonErr
        return when (code) {
            502 -> "Unable to reach DUIT right now. Please try again."
            503 -> "DUIT is momentarily busy. Try again in a few seconds."
            504 -> "Request timed out. Please try again."
            else -> {
                val trimmed = body.trim()
                if (trimmed.isBlank() || trimmed.startsWith("<") || trimmed.contains("<html", ignoreCase = true)) {
                    "Couldn't complete your request ($code). Please try again."
                } else {
                    trimmed.take(180)
                }
            }
        }
    }

    private fun executeJson(req: Request): JSONObject {
        http.newCall(req).execute().use { resp ->
            val text = resp.body?.string().orEmpty()
            if (!resp.isSuccessful) {
                throw IOException(formatHttpError(resp.code, text))
            }
            return if (text.isBlank()) JSONObject() else JSONObject(text)
        }
    }

    private fun parseStringArray(arr: JSONArray?): List<String> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val item = arr.optString(i)
                if (item.isNotBlank()) add(item)
            }
        }
    }

    private fun parseTurns(arr: JSONArray?): List<TurnItem> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                add(
                    TurnItem(
                        role = obj.optString("role", "user"),
                        content = obj.optString("content"),
                        bubbles = parseStringArray(obj.optJSONArray("bubbles")),
                        reaction = obj.optString("reaction")
                    )
                )
            }
        }
    }

    private fun parsePendingCards(arr: JSONArray?): List<PendingCard> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                add(
                    PendingCard(
                        shortCode = obj.optString("short_code"),
                        toolName = obj.optString("tool_name"),
                        summary = obj.optString("summary"),
                        cardText = obj.optString("card_text"),
                        trustTainted = obj.optBoolean("trust_tainted", false),
                        expiresAt = obj.optLong("expires_at", 0L)
                    )
                )
            }
        }
    }

    private fun parseConnections(arr: JSONArray?): List<ConnectionItem> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                add(
                    ConnectionItem(
                        provider = obj.optString("provider"),
                        label = obj.optString("label"),
                        connected = obj.optBoolean("connected", false),
                        enabled = obj.optBoolean("enabled", false),
                        description = obj.optString("description"),
                        category = obj.optString("category", "Integrations"),
                        accentHex = obj.optString("accent_hex", "#1ECA60"),
                        authMode = obj.optString("auth_mode", "oauth"),
                        setupHint = obj.optString("setup_hint"),
                        setupUrl = obj.optString("setup_url"),
                        keyPlaceholder = obj.optString("key_placeholder"),
                        supportsTier = obj.optBoolean("supports_tier", false)
                    )
                )
            }
        }
    }

    private fun parseTasks(arr: JSONArray?): List<TaskItem> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                add(
                    TaskItem(
                        id = obj.optString("id"),
                        title = obj.optString("title"),
                        status = obj.optString("status"),
                        repeatRule = obj.optString("repeat_rule"),
                        dueAt = obj.optString("due_at")
                    )
                )
            }
        }
    }

    suspend fun syncNotifications(
        baseUrl: String,
        token: String,
        since: String? = null
    ): Result<NotificationsSyncResponse> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val urlBuilder = StringBuilder("$cleanBase/api/mobile/notifications?unread=true")
            if (!since.isNullOrBlank()) {
                urlBuilder.append("&since=").append(java.net.URLEncoder.encode(since.trim(), "UTF-8"))
            }
            val req = Request.Builder()
                .url(urlBuilder.toString())
                .header("Authorization", "Bearer $token")
                .get()
                .build()
            val raw = executeJson(req)
            parseNotificationsSyncResponse(raw)
        }
    }

    internal fun parseNotificationsSyncResponse(raw: JSONObject): NotificationsSyncResponse {
        val items = parseNotifications(raw.optJSONArray("notifications")).toMutableList()
        val seenIds = items.map { it.id }.toMutableSet()
        val outboxArr = raw.optJSONArray("outbox")
        if (outboxArr != null) {
            for (i in 0 until outboxArr.length()) {
                val o = outboxArr.optJSONObject(i) ?: continue
                val payloadStr = o.optString("payload_json")
                if (payloadStr.isBlank()) continue
                val p = runCatching { JSONObject(payloadStr) }.getOrNull() ?: continue
                val id = p.optString("id", o.optString("id"))
                val body = p.optString("body")
                if (id.isBlank() || body.isBlank() || !seenIds.add(id)) continue
                items.add(
                    MobileNotificationItem(
                        id = id,
                        title = p.optString("title", "DUIT Update"),
                        body = body,
                        category = p.optString("category", o.optString("type", "alert")),
                        priority = p.optString("priority", "high"),
                        actionHint = p.optString("action_hint"),
                        createdAt = p.optString("created_at", o.optString("created_at"))
                    )
                )
            }
        }
        return NotificationsSyncResponse(
            notifications = items,
            scheduleDelta = parseScheduleItems(raw.optJSONArray("schedule_delta")),
            cursor = raw.optString("cursor")
        )
    }

    suspend fun fetchNotifications(
        baseUrl: String,
        token: String,
        unreadOnly: Boolean = true
    ): Result<List<MobileNotificationItem>> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val suffix = if (unreadOnly) "?unread=true" else ""
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/notifications$suffix")
                .header("Authorization", "Bearer $token")
                .get()
                .build()
            val raw = executeJson(req)
            parseNotifications(raw.optJSONArray("notifications"))
        }
    }

    suspend fun ackNotifications(
        baseUrl: String,
        token: String,
        ids: List<String>,
        doneCommitmentIds: List<String> = emptyList(),
        doneTaskIds: List<String> = emptyList()
    ): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            val cleanBase = baseUrl.trim().trimEnd('/')
            val payload = JSONObject().put("ids", JSONArray(ids))
            if (doneCommitmentIds.isNotEmpty()) {
                payload.put("done_commitment_ids", JSONArray(doneCommitmentIds))
            }
            if (doneTaskIds.isNotEmpty()) {
                payload.put("done_task_ids", JSONArray(doneTaskIds))
            }
            val req = Request.Builder()
                .url("$cleanBase/api/mobile/notifications/ack")
                .header("Authorization", "Bearer $token")
                .post(payload.toString().toRequestBody(jsonMedia))
                .build()
            executeJson(req)
            Unit
        }
    }

    private fun parseNotifications(arr: JSONArray?): List<MobileNotificationItem> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                val id = obj.optString("id")
                val body = obj.optString("body")
                if (id.isBlank() || body.isBlank()) continue
                add(
                    MobileNotificationItem(
                        id = id,
                        title = obj.optString("title", "DUIT Update"),
                        body = body,
                        category = obj.optString("category", "alert"),
                        priority = obj.optString("priority", "high"),
                        actionHint = obj.optString("action_hint"),
                        createdAt = obj.optString("created_at")
                    )
                )
            }
        }
    }

    private fun parseJobs(arr: JSONArray?): List<JobItem> {
        if (arr == null) return emptyList()
        return buildList {
            for (i in 0 until arr.length()) {
                val obj = arr.optJSONObject(i) ?: continue
                add(
                    JobItem(
                        id = obj.optString("id"),
                        title = obj.optString("title"),
                        status = obj.optString("status"),
                        repeatRule = obj.optString("repeat_rule"),
                        autoExecute = obj.optBoolean("auto_execute", false),
                        nextRunAt = obj.optString("next_run_at")
                    )
                )
            }
        }
    }
}
