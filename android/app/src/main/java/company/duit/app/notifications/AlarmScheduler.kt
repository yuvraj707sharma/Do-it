package company.duit.app.notifications

import android.app.AlarmManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Build
import company.duit.app.data.ScheduleAlarmItem
import company.duit.app.data.SessionPrefs
import org.json.JSONArray
import org.json.JSONObject
import java.util.Calendar
import kotlin.math.abs

object AlarmScheduler {
    private const val MORNING_BRIEF_SYNC_ID = "system:morning_brief_sync"

    internal fun serializeAlarms(items: List<ScheduleAlarmItem>): String {
        val arr = JSONArray()
        for (item in items) {
            arr.put(
                JSONObject()
                    .put("id", item.id)
                    .put("commitment_id", item.commitmentId)
                    .put("task_id", item.taskId)
                    .put("title", item.title)
                    .put("body", item.body)
                    .put("fire_at_epoch_ms", item.fireAtEpochMs)
                    .put("action", item.action)
            )
        }
        return arr.toString()
    }

    internal fun deserializeAlarms(rawJson: String?): List<ScheduleAlarmItem> {
        if (rawJson.isNullOrBlank()) return emptyList()
        val arr = runCatching { JSONArray(rawJson) }.getOrNull() ?: return emptyList()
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

    internal fun mergeScheduleDelta(
        existing: List<ScheduleAlarmItem>,
        delta: List<ScheduleAlarmItem>,
        nowMs: Long
    ): List<ScheduleAlarmItem> {
        val map = LinkedHashMap<String, ScheduleAlarmItem>()
        for (item in existing) {
            if (item.fireAtEpochMs > nowMs - 60_000L) {
                map[item.id] = item
            }
        }
        for (item in delta) {
            if (item.id.isBlank()) continue
            if (item.action == "cancel") {
                map.remove(item.id)
            } else if (item.fireAtEpochMs > nowMs - 60_000L && item.title.isNotBlank()) {
                map[item.id] = item.copy(action = "upsert")
            }
        }
        return map.values.sortedBy { it.fireAtEpochMs }
    }

    internal fun nextMorningSyncEpochMs(nowMs: Long = System.currentTimeMillis()): Long {
        val cal = Calendar.getInstance().apply {
            timeInMillis = nowMs
            set(Calendar.HOUR_OF_DAY, 7)
            set(Calendar.MINUTE, 55)
            set(Calendar.SECOND, 0)
            set(Calendar.MILLISECOND, 0)
            if (timeInMillis <= nowMs) {
                add(Calendar.DAY_OF_YEAR, 1)
            }
        }
        return cal.timeInMillis
    }

    fun applyScheduleDelta(
        context: Context,
        prefs: SessionPrefs,
        delta: List<ScheduleAlarmItem>,
        nowMs: Long = System.currentTimeMillis()
    ) {
        val current = deserializeAlarms(prefs.loadScheduledAlarmsJson())
        for (item in delta) {
            if (item.action == "cancel") {
                cancelPendingAlarm(context, item.id)
            }
        }
        val merged = mergeScheduleDelta(current, delta, nowMs)
        prefs.saveScheduledAlarmsJson(serializeAlarms(merged))
        for (item in merged) {
            scheduleExact(context, item, nowMs)
        }
    }

    fun removeAlarm(context: Context, prefs: SessionPrefs, id: String) {
        cancelPendingAlarm(context, id)
        val remaining = deserializeAlarms(prefs.loadScheduledAlarmsJson()).filterNot { it.id == id }
        prefs.saveScheduledAlarmsJson(serializeAlarms(remaining))
    }

    fun snooze10Minutes(
        context: Context,
        prefs: SessionPrefs,
        item: ScheduleAlarmItem,
        nowMs: Long = System.currentTimeMillis()
    ) {
        val snoozed = item.copy(
            fireAtEpochMs = nowMs + 10 * 60_000L,
            action = "upsert"
        )
        applyScheduleDelta(context, prefs, listOf(snoozed), nowMs)
    }

    fun rescheduleAll(
        context: Context,
        prefs: SessionPrefs,
        nowMs: Long = System.currentTimeMillis()
    ) {
        DuitNotificationHelper.ensureChannel(context)
        val cleaned = mergeScheduleDelta(deserializeAlarms(prefs.loadScheduledAlarmsJson()), emptyList(), nowMs)
        prefs.saveScheduledAlarmsJson(serializeAlarms(cleaned))
        for (item in cleaned) {
            scheduleExact(context, item, nowMs)
        }
        scheduleMorningBriefSyncAlarm(context, nowMs)
    }

    fun cancelAll(context: Context, prefs: SessionPrefs) {
        val existing = deserializeAlarms(prefs.loadScheduledAlarmsJson())
        for (item in existing) {
            cancelPendingAlarm(context, item.id)
        }
        prefs.saveScheduledAlarmsJson("[]")
        cancelMorningBriefSyncAlarm(context)
    }

    fun scheduleMorningBriefSyncAlarm(context: Context, nowMs: Long = System.currentTimeMillis()) {
        val am = context.getSystemService(Context.ALARM_SERVICE) as? AlarmManager ?: return
        val fireMs = nextMorningSyncEpochMs(nowMs)
        val intent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ReminderAlarmReceiver.ACTION_MORNING_BRIEF_SYNC
        }
        val pi = PendingIntent.getBroadcast(
            context,
            requestCodeFor(MORNING_BRIEF_SYNC_ID),
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        setExactSafely(am, fireMs, pi)
    }

    private fun cancelMorningBriefSyncAlarm(context: Context) {
        val am = context.getSystemService(Context.ALARM_SERVICE) as? AlarmManager ?: return
        val intent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ReminderAlarmReceiver.ACTION_MORNING_BRIEF_SYNC
        }
        val pi = PendingIntent.getBroadcast(
            context,
            requestCodeFor(MORNING_BRIEF_SYNC_ID),
            intent,
            PendingIntent.FLAG_NO_CREATE or PendingIntent.FLAG_IMMUTABLE
        )
        if (pi != null) {
            am.cancel(pi)
            pi.cancel()
        }
    }

    fun scheduleExact(
        context: Context,
        item: ScheduleAlarmItem,
        nowMs: Long = System.currentTimeMillis()
    ) {
        if (item.id.isBlank() || item.title.isBlank()) return
        val am = context.getSystemService(Context.ALARM_SERVICE) as? AlarmManager ?: return
        val triggerAt = maxOf(item.fireAtEpochMs, nowMs + 1_000L)
        val pi = buildFirePendingIntent(context, item)
        setExactSafely(am, triggerAt, pi)
    }

    private fun cancelPendingAlarm(context: Context, alarmId: String) {
        val am = context.getSystemService(Context.ALARM_SERVICE) as? AlarmManager ?: return
        val intent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ReminderAlarmReceiver.ACTION_FIRE_ALARM
            putExtra(ReminderAlarmReceiver.EXTRA_ALARM_ID, alarmId)
        }
        val pi = PendingIntent.getBroadcast(
            context,
            requestCodeFor(alarmId),
            intent,
            PendingIntent.FLAG_NO_CREATE or PendingIntent.FLAG_IMMUTABLE
        )
        if (pi != null) {
            am.cancel(pi)
            pi.cancel()
        }
    }

    private fun buildFirePendingIntent(context: Context, item: ScheduleAlarmItem): PendingIntent {
        val intent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ReminderAlarmReceiver.ACTION_FIRE_ALARM
            putExtra(ReminderAlarmReceiver.EXTRA_ALARM_ID, item.id)
            putExtra(ReminderAlarmReceiver.EXTRA_COMMITMENT_ID, item.commitmentId)
            putExtra(ReminderAlarmReceiver.EXTRA_TASK_ID, item.taskId)
            putExtra(ReminderAlarmReceiver.EXTRA_TITLE, item.title)
            putExtra(ReminderAlarmReceiver.EXTRA_BODY, item.body)
        }
        return PendingIntent.getBroadcast(
            context,
            requestCodeFor(item.id),
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
    }

    private fun setExactSafely(am: AlarmManager, triggerAtMs: Long, pi: PendingIntent) {
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                if (am.canScheduleExactAlarms()) {
                    am.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, triggerAtMs, pi)
                } else {
                    am.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, triggerAtMs, pi)
                }
            } else {
                am.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, triggerAtMs, pi)
            }
        } catch (_: SecurityException) {
            am.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, triggerAtMs, pi)
        }
    }

    internal fun requestCodeFor(id: String): Int = 20_000 + abs(id.hashCode() % 1_000_000)
}
