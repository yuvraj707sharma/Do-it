package company.duit.app.notifications

import company.duit.app.data.MobileNotificationItem
import org.junit.Assert.assertEquals
import org.junit.Test

class DuitNotificationHelperTest {

    @Test
    fun filterUnseenNotifications_deduplicatesAndSkipsBlank() {
        val seen = setOf("n1")
        val incoming = listOf(
            MobileNotificationItem(id = "n1", title = "Old", body = "Already shown"),
            MobileNotificationItem(id = "n2", title = "New Alert", body = "Meeting in 15 min"),
            MobileNotificationItem(id = "n2", title = "Dup", body = "Meeting in 15 min"),
            MobileNotificationItem(id = "n3", title = "Empty", body = "   ")
        )

        val fresh = DuitNotificationHelper.filterUnseenNotifications(incoming, seen)
        assertEquals(1, fresh.size)
        assertEquals("n2", fresh[0].id)
    }
}
