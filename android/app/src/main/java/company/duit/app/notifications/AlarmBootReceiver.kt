package company.duit.app.notifications

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import company.duit.app.data.SessionPrefs

class AlarmBootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action ?: return
        if (action != Intent.ACTION_BOOT_COMPLETED && action != Intent.ACTION_MY_PACKAGE_REPLACED) {
            return
        }
        val prefs = SessionPrefs(context)
        if (prefs.load() == null) return
        AlarmScheduler.rescheduleAll(context, prefs)
        NotificationSyncWorker.schedule(context)
    }
}
