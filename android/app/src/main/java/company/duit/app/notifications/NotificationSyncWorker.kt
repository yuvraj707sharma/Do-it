package company.duit.app.notifications

import android.content.Context
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.OutOfQuotaPolicy
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import company.duit.app.data.DuitApiClient
import company.duit.app.data.SessionPrefs
import java.util.concurrent.TimeUnit
import kotlin.random.Random

class NotificationSyncWorker(
    appContext: Context,
    params: WorkerParameters
) : CoroutineWorker(appContext, params) {

    override suspend fun doWork(): Result {
        val prefs = SessionPrefs(applicationContext)
        val session = prefs.load() ?: return Result.success()
        val api = DuitApiClient()

        // 1. Flush any offline "Done" taps first.
        val doneComms = prefs.loadPendingDoneCommitmentIds().toList()
        val doneTasks = prefs.loadPendingDoneTaskIds().toList()
        if (doneComms.isNotEmpty() || doneTasks.isNotEmpty()) {
            val flushRes = api.ackNotifications(
                baseUrl = session.baseUrl,
                token = session.token,
                ids = emptyList(),
                doneCommitmentIds = doneComms,
                doneTaskIds = doneTasks
            )
            if (flushRes.isSuccess) {
                prefs.clearPendingDoneIds()
            }
        }

        // 2. Sync cursor-based outbox + notifications + schedule deltas.
        val syncResult = api.syncNotifications(
            baseUrl = session.baseUrl,
            token = session.token,
            since = prefs.loadNotificationCursor()
        )
        val sync = syncResult.getOrElse {
            return Result.retry()
        }

        if (sync.scheduleDelta.isNotEmpty()) {
            AlarmScheduler.applyScheduleDelta(applicationContext, prefs, sync.scheduleDelta)
        }

        if (sync.notifications.isNotEmpty()) {
            val deliveredIds = DuitNotificationHelper.showNewNotifications(
                applicationContext,
                prefs,
                sync.notifications
            )
            if (deliveredIds.isNotEmpty()) {
                api.ackNotifications(session.baseUrl, session.token, deliveredIds)
            }
        }

        if (sync.cursor.isNotBlank()) {
            prefs.saveNotificationCursor(sync.cursor)
        }
        return Result.success()
    }

    companion object {
        private const val UNIQUE_WORK_NAME = "duit_notification_sync"
        private const val UNIQUE_ONETIME_SYNC = "duit_notification_onetime_sync"

        fun schedule(context: Context) {
            DuitNotificationHelper.ensureChannel(context)
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .build()
            val jitterSeconds = Random.nextLong(5L, 45L)
            val req = PeriodicWorkRequestBuilder<NotificationSyncWorker>(15, TimeUnit.MINUTES)
                .setConstraints(constraints)
                .setInitialDelay(jitterSeconds, TimeUnit.SECONDS)
                .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
                .build()
            WorkManager.getInstance(context).enqueueUniquePeriodicWork(
                UNIQUE_WORK_NAME,
                ExistingPeriodicWorkPolicy.KEEP,
                req
            )
        }

        fun enqueueConnectedSync(context: Context) {
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .build()
            val req = OneTimeWorkRequestBuilder<NotificationSyncWorker>()
                .setConstraints(constraints)
                .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 30, TimeUnit.SECONDS)
                .build()
            WorkManager.getInstance(context).enqueueUniqueWork(
                UNIQUE_ONETIME_SYNC,
                ExistingWorkPolicy.KEEP,
                req
            )
        }

        fun enqueueExpedited(context: Context) {
            val constraints = Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .build()
            val req = OneTimeWorkRequestBuilder<NotificationSyncWorker>()
                .setConstraints(constraints)
                .setExpedited(OutOfQuotaPolicy.RUN_AS_NON_EXPEDITED_WORK_REQUEST)
                .build()
            WorkManager.getInstance(context).enqueueUniqueWork(
                UNIQUE_ONETIME_SYNC,
                ExistingWorkPolicy.REPLACE,
                req
            )
        }

        fun cancel(context: Context) {
            WorkManager.getInstance(context).cancelUniqueWork(UNIQUE_WORK_NAME)
            WorkManager.getInstance(context).cancelUniqueWork(UNIQUE_ONETIME_SYNC)
        }
    }
}
