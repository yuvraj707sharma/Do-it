package company.duit.app.data

import android.content.Context

data class StoredSession(
    val baseUrl: String,
    val token: String,
    val userId: String
)

data class AppPreferences(
    val hapticsEnabled: Boolean = true,
    val typewriterEnabled: Boolean = true
)

class SessionPrefs(context: Context) {
    private val prefs = context.getSharedPreferences("duit_mobile_prefs", Context.MODE_PRIVATE)

    fun load(): StoredSession? {
        val token = prefs.getString("token", null)?.takeIf { it.isNotBlank() } ?: return null
        val baseUrl = prefs.getString("base_url", "http://127.0.0.1:5122") ?: "http://127.0.0.1:5122"
        val userId = prefs.getString("user_id", "") ?: ""
        return StoredSession(baseUrl = baseUrl, token = token, userId = userId)
    }

    fun loadSavedBaseUrl(): String =
        prefs.getString("base_url", "http://127.0.0.1:5122") ?: "http://127.0.0.1:5122"

    fun save(baseUrl: String, token: String, userId: String) {
        prefs.edit()
            .putString("base_url", baseUrl.trim().trimEnd('/'))
            .putString("token", token)
            .putString("user_id", userId)
            .apply()
    }

    fun updateBaseUrl(baseUrl: String) {
        prefs.edit()
            .putString("base_url", baseUrl.trim().trimEnd('/'))
            .apply()
    }

    fun loadAppPrefs(): AppPreferences = AppPreferences(
        hapticsEnabled = prefs.getBoolean("pref_haptics", true),
        typewriterEnabled = prefs.getBoolean("pref_typewriter", true)
    )

    fun saveAppPrefs(appPrefs: AppPreferences) {
        prefs.edit()
            .putBoolean("pref_haptics", appPrefs.hapticsEnabled)
            .putBoolean("pref_typewriter", appPrefs.typewriterEnabled)
            .apply()
    }

    fun saveCachedStateJson(rawJson: String) {
        prefs.edit().putString("cached_state_json", rawJson).apply()
    }

    fun loadCachedStateJson(): String? =
        prefs.getString("cached_state_json", null)?.takeIf { it.isNotBlank() }

    fun clearCachedStateOnly() {
        prefs.edit().remove("cached_state_json").apply()
    }

    fun loadNotifiedIds(): Set<String> =
        prefs.getStringSet("notified_ids", emptySet())?.toSet() ?: emptySet()

    fun saveNotifiedIds(ids: Set<String>) {
        val capped = if (ids.size > 80) ids.toList().takeLast(80).toSet() else ids
        prefs.edit().putStringSet("notified_ids", capped).apply()
    }

    fun loadNotificationCursor(): String? =
        prefs.getString("notif_cursor", null)?.takeIf { it.isNotBlank() }

    fun saveNotificationCursor(cursor: String) {
        if (cursor.isNotBlank()) {
            prefs.edit().putString("notif_cursor", cursor.trim()).apply()
        }
    }

    fun loadScheduledAlarmsJson(): String? =
        prefs.getString("scheduled_alarms_json", null)?.takeIf { it.isNotBlank() }

    fun saveScheduledAlarmsJson(rawJson: String) {
        prefs.edit().putString("scheduled_alarms_json", rawJson).apply()
    }

    fun addPendingDoneIds(commitmentId: String = "", taskId: String = "") {
        val editor = prefs.edit()
        if (commitmentId.isNotBlank()) {
            val cur = prefs.getStringSet("pending_done_commitments", emptySet())?.toMutableSet() ?: mutableSetOf()
            cur.add(commitmentId.trim())
            editor.putStringSet("pending_done_commitments", cur)
        }
        if (taskId.isNotBlank()) {
            val cur = prefs.getStringSet("pending_done_tasks", emptySet())?.toMutableSet() ?: mutableSetOf()
            cur.add(taskId.trim())
            editor.putStringSet("pending_done_tasks", cur)
        }
        editor.apply()
    }

    fun loadPendingDoneCommitmentIds(): Set<String> =
        prefs.getStringSet("pending_done_commitments", emptySet())?.toSet() ?: emptySet()

    fun loadPendingDoneTaskIds(): Set<String> =
        prefs.getStringSet("pending_done_tasks", emptySet())?.toSet() ?: emptySet()

    fun clearPendingDoneIds() {
        prefs.edit()
            .remove("pending_done_commitments")
            .remove("pending_done_tasks")
            .apply()
    }

    fun isAutostartTipDismissed(): Boolean =
        prefs.getBoolean("autostart_tip_dismissed", false)

    fun setAutostartTipDismissed() {
        prefs.edit().putBoolean("autostart_tip_dismissed", true).apply()
    }

    fun clearTokenKeepUrl() {
        prefs.edit()
            .remove("token")
            .remove("user_id")
            .remove("cached_state_json")
            .remove("notif_cursor")
            .remove("scheduled_alarms_json")
            .remove("notified_ids")
            .remove("pending_done_commitments")
            .remove("pending_done_tasks")
            .apply()
    }
}
