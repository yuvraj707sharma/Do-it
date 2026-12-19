package company.duit.app.notifications

import company.duit.app.data.DuitApiClient
import company.duit.app.data.ScheduleAlarmItem
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.Calendar

class AlarmSchedulerTest {

    @Test
    fun mergeScheduleDelta_upsertsCancelsAndDropsExpired() {
        val now = 1_700_000_000_000L
        val existing = listOf(
            ScheduleAlarmItem(id = "task:1", taskId = "1", title = "Keep me", fireAtEpochMs = now + 60_000L),
            ScheduleAlarmItem(id = "task:2", taskId = "2", title = "Cancel me", fireAtEpochMs = now + 120_000L),
            ScheduleAlarmItem(id = "task:old", taskId = "old", title = "Expired", fireAtEpochMs = now - 120_000L)
        )
        val delta = listOf(
            ScheduleAlarmItem(id = "task:2", taskId = "2", title = "Cancel me", fireAtEpochMs = now + 120_000L, action = "cancel"),
            ScheduleAlarmItem(id = "comm:3", commitmentId = "3", title = "Call mom", fireAtEpochMs = now + 30_000L, action = "upsert")
        )

        val merged = AlarmScheduler.mergeScheduleDelta(existing, delta, now)
        assertEquals(listOf("comm:3", "task:1"), merged.map { it.id })
    }

    @Test
    fun serializeDeserializeRoundTrip_preservesAllFields() {
        val items = listOf(
            ScheduleAlarmItem(
                id = "comm:abc",
                commitmentId = "abc",
                title = "Pay rent",
                body = "Due at 09:00",
                fireAtEpochMs = 1_800_000_123_000L,
                action = "upsert"
            )
        )
        val raw = AlarmScheduler.serializeAlarms(items)
        val parsed = AlarmScheduler.deserializeAlarms(raw)
        assertEquals(items, parsed)
    }

    @Test
    fun nextMorningSyncEpochMs_alwaysTargetsFuture0755() {
        val calBefore = Calendar.getInstance().apply {
            set(2026, Calendar.DECEMBER, 14, 7, 10, 0)
            set(Calendar.MILLISECOND, 0)
        }
        val targetBefore = Calendar.getInstance().apply {
            timeInMillis = AlarmScheduler.nextMorningSyncEpochMs(calBefore.timeInMillis)
        }
        assertEquals(14, targetBefore.get(Calendar.DAY_OF_MONTH))
        assertEquals(7, targetBefore.get(Calendar.HOUR_OF_DAY))
        assertEquals(55, targetBefore.get(Calendar.MINUTE))

        val calAfter = Calendar.getInstance().apply {
            set(2026, Calendar.DECEMBER, 14, 8, 5, 0)
            set(Calendar.MILLISECOND, 0)
        }
        val targetAfter = Calendar.getInstance().apply {
            timeInMillis = AlarmScheduler.nextMorningSyncEpochMs(calAfter.timeInMillis)
        }
        assertEquals(15, targetAfter.get(Calendar.DAY_OF_MONTH))
        assertEquals(7, targetAfter.get(Calendar.HOUR_OF_DAY))
        assertEquals(55, targetAfter.get(Calendar.MINUTE))
    }

    @Test
    fun parseNotificationsSyncResponse_extractsOutboxCursorAndScheduleDelta() {
        val json = JSONObject(
            """
            {
              "notifications": [],
              "outbox": [
                {
                  "id": "out_1",
                  "type": "briefing",
                  "payload_json": "{\"id\":\"out_1\",\"title\":\"Morning Brief\",\"body\":\"Call mom at 9 AM\",\"category\":\"briefing\",\"priority\":\"high\"}"
                }
              ],
              "schedule_delta": [
                {
                  "id": "comm:c1",
                  "commitment_id": "c1",
                  "title": "Call mom",
                  "body": "Open commitment due",
                  "fire_at_epoch_ms": 1800000999000,
                  "action": "upsert"
                }
              ],
              "cursor": "2026-12-14T08:00:00Z"
            }
            """.trimIndent()
        )
        val parsed = DuitApiClient().parseNotificationsSyncResponse(json)
        assertEquals(1, parsed.notifications.size)
        assertEquals("Morning Brief", parsed.notifications[0].title)
        assertEquals("out_1", parsed.notifications[0].id)
        assertEquals(1, parsed.scheduleDelta.size)
        assertTrue(parsed.scheduleDelta[0].commitmentId == "c1")
        assertEquals("2026-12-14T08:00:00Z", parsed.cursor)
    }
}
