package company.duit.app.notifications

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import company.duit.app.MainActivity
import company.duit.app.R
import company.duit.app.data.ScheduleAlarmItem
import company.duit.app.data.SessionPrefs

class ReminderAlarmReceiver : BroadcastReceiver() {

    override fun onReceive(context: Context, intent: Intent) {
        val prefs = SessionPrefs(context)
        when (intent.action) {
            ACTION_FIRE_ALARM -> handleFireAlarm(context, prefs, intent)
            ACTION_DONE -> handleDone(context, prefs, intent)
            ACTION_SNOOZE -> handleSnooze(context, prefs, intent)
            ACTION_MORNING_BRIEF_SYNC -> {
                NotificationSyncWorker.enqueueExpedited(context)
                AlarmScheduler.scheduleMorningBriefSyncAlarm(context)
            }
        }
    }

    private fun handleFireAlarm(context: Context, prefs: SessionPrefs, intent: Intent) {
        val alarmId = intent.getStringExtra(EXTRA_ALARM_ID).orEmpty()
        val commitmentId = intent.getStringExtra(EXTRA_COMMITMENT_ID).orEmpty()
        val taskId = intent.getStringExtra(EXTRA_TASK_ID).orEmpty()
        val title = intent.getStringExtra(EXTRA_TITLE).orEmpty().ifBlank { "DUIT Reminder" }
        val body = intent.getStringExtra(EXTRA_BODY).orEmpty().ifBlank { title }

        if (alarmId.isNotBlank()) {
            AlarmScheduler.removeAlarm(context, prefs, alarmId)
        }

        DuitNotificationHelper.ensureChannel(context)
        if (!DuitNotificationHelper.hasNotificationPermission(context)) {
            return
        }

        val notifId = AlarmScheduler.requestCodeFor(alarmId.ifBlank { title })
        val tapIntent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val contentPi = PendingIntent.getActivity(
            context,
            notifId,
            tapIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val doneIntent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ACTION_DONE
            putExtra(EXTRA_ALARM_ID, alarmId)
            putExtra(EXTRA_COMMITMENT_ID, commitmentId)
            putExtra(EXTRA_TASK_ID, taskId)
            putExtra(EXTRA_NOTIFICATION_ID, notifId)
        }
        val donePi = PendingIntent.getBroadcast(
            context,
            notifId + 1,
            doneIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val snoozeIntent = Intent(context, ReminderAlarmReceiver::class.java).apply {
            action = ACTION_SNOOZE
            putExtra(EXTRA_ALARM_ID, alarmId)
            putExtra(EXTRA_COMMITMENT_ID, commitmentId)
            putExtra(EXTRA_TASK_ID, taskId)
            putExtra(EXTRA_TITLE, title)
            putExtra(EXTRA_BODY, body)
            putExtra(EXTRA_NOTIFICATION_ID, notifId)
        }
        val snoozePi = PendingIntent.getBroadcast(
            context,
            notifId + 2,
            snoozeIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val notification = NotificationCompat.Builder(context, DuitNotificationHelper.CHANNEL_ID)
            .setSmallIcon(R.mipmap.ic_launcher)
            .setContentTitle(title)
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setCategory(NotificationCompat.CATEGORY_REMINDER)
            .setAutoCancel(true)
            .setContentIntent(contentPi)
            .addAction(0, "Done", donePi)
            .addAction(0, "Snooze 10m", snoozePi)
            .build()

        runCatching {
            NotificationManagerCompat.from(context).notify(notifId, notification)
        }
    }

    private fun handleDone(context: Context, prefs: SessionPrefs, intent: Intent) {
        val alarmId = intent.getStringExtra(EXTRA_ALARM_ID).orEmpty()
        val commitmentId = intent.getStringExtra(EXTRA_COMMITMENT_ID).orEmpty()
        val taskId = intent.getStringExtra(EXTRA_TASK_ID).orEmpty()
        val notifId = intent.getIntExtra(EXTRA_NOTIFICATION_ID, 0)

        if (notifId != 0) {
            NotificationManagerCompat.from(context).cancel(notifId)
        }
        if (alarmId.isNotBlank()) {
            AlarmScheduler.removeAlarm(context, prefs, alarmId)
        }
        prefs.addPendingDoneIds(commitmentId = commitmentId, taskId = taskId)
        NotificationSyncWorker.enqueueConnectedSync(context)
    }

    private fun handleSnooze(context: Context, prefs: SessionPrefs, intent: Intent) {
        val alarmId = intent.getStringExtra(EXTRA_ALARM_ID).orEmpty().ifBlank {
            "snooze:${System.currentTimeMillis()}"
        }
        val commitmentId = intent.getStringExtra(EXTRA_COMMITMENT_ID).orEmpty()
        val taskId = intent.getStringExtra(EXTRA_TASK_ID).orEmpty()
        val title = intent.getStringExtra(EXTRA_TITLE).orEmpty().ifBlank { "DUIT Reminder" }
        val body = intent.getStringExtra(EXTRA_BODY).orEmpty()
        val notifId = intent.getIntExtra(EXTRA_NOTIFICATION_ID, 0)

        if (notifId != 0) {
            NotificationManagerCompat.from(context).cancel(notifId)
        }
        AlarmScheduler.snooze10Minutes(
            context = context,
            prefs = prefs,
            item = ScheduleAlarmItem(
                id = alarmId,
                commitmentId = commitmentId,
                taskId = taskId,
                title = title,
                body = body,
                fireAtEpochMs = System.currentTimeMillis() + 10 * 60_000L
            )
        )
    }

    companion object {
        const val ACTION_FIRE_ALARM = "company.duit.app.action.FIRE_ALARM"
        const val ACTION_DONE = "company.duit.app.action.REMINDER_DONE"
        const val ACTION_SNOOZE = "company.duit.app.action.REMINDER_SNOOZE"
        const val ACTION_MORNING_BRIEF_SYNC = "company.duit.app.action.MORNING_BRIEF_SYNC"

        const val EXTRA_ALARM_ID = "alarm_id"
        const val EXTRA_COMMITMENT_ID = "commitment_id"
        const val EXTRA_TASK_ID = "task_id"
        const val EXTRA_TITLE = "title"
        const val EXTRA_BODY = "body"
        const val EXTRA_NOTIFICATION_ID = "notification_id"
    }
}
