package company.duit.app.notifications

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import company.duit.app.MainActivity
import company.duit.app.R
import company.duit.app.data.MobileNotificationItem
import company.duit.app.data.SessionPrefs

object DuitNotificationHelper {
    const val CHANNEL_ID = "duit_important_updates"

    fun ensureChannel(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
        val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as? NotificationManager ?: return
        val existing = nm.getNotificationChannel(CHANNEL_ID)
        if (existing != null) return
        val channel = NotificationChannel(
            CHANNEL_ID,
            "DUIT Important Updates",
            NotificationManager.IMPORTANCE_HIGH
        ).apply {
            description = "Proactive reminders, briefings, urgent alerts, and connector status updates from DUIT."
            enableVibration(true)
        }
        nm.createNotificationChannel(channel)
    }

    fun hasNotificationPermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) return true
        return ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) ==
            PackageManager.PERMISSION_GRANTED
    }

    internal fun filterUnseenNotifications(
        items: List<MobileNotificationItem>,
        alreadyNotifiedIds: Set<String>
    ): List<MobileNotificationItem> {
        val seen = HashSet<String>(alreadyNotifiedIds)
        return buildList {
            for (item in items) {
                if (item.id.isBlank() || item.body.isBlank()) continue
                if (seen.add(item.id)) {
                    add(item)
                }
            }
        }
    }

    /**
     * Posts Android system notifications for any unseen items and returns their IDs so the caller can ack them.
     */
    fun showNewNotifications(
        context: Context,
        prefs: SessionPrefs,
        items: List<MobileNotificationItem>
    ): List<String> {
        if (items.isEmpty()) return emptyList()
        ensureChannel(context)
        val seen = prefs.loadNotifiedIds()
        val fresh = filterUnseenNotifications(items, seen)
        if (fresh.isEmpty()) return emptyList()

        val updatedSeen = HashSet(seen).apply {
            fresh.forEach { add(it.id) }
        }
        prefs.saveNotifiedIds(updatedSeen)

        if (!hasNotificationPermission(context)) {
            return fresh.map { it.id }
        }

        val tapIntent = Intent(context, MainActivity::class.java).apply {
            flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP
        }
        val contentPendingIntent = PendingIntent.getActivity(
            context,
            1001,
            tapIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )

        val nm = NotificationManagerCompat.from(context)
        for (item in fresh) {
            val priority = if (item.priority == "normal") {
                NotificationCompat.PRIORITY_DEFAULT
            } else {
                NotificationCompat.PRIORITY_HIGH
            }
            val cleanBody = item.body.replace(" ||| ", "\n").trim()
            val builder = NotificationCompat.Builder(context, CHANNEL_ID)
                .setSmallIcon(R.mipmap.ic_launcher)
                .setContentTitle(item.title.ifBlank { "DUIT Update" })
                .setContentText(cleanBody)
                .setStyle(NotificationCompat.BigTextStyle().bigText(cleanBody))
                .setPriority(priority)
                .setAutoCancel(true)
                .setContentIntent(contentPendingIntent)
                .setCategory(NotificationCompat.CATEGORY_MESSAGE)

            runCatching {
                nm.notify(item.id.hashCode(), builder.build())
            }
        }
        return fresh.map { it.id }
    }
}
