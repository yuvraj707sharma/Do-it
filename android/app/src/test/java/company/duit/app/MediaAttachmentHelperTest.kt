package company.duit.app

import company.duit.app.engine.MediaAttachmentHelper
import org.junit.Assert.assertEquals
import org.junit.Test

class MediaAttachmentHelperTest {

    @Test
    fun computeSampleSizeHalvesLargeImagesWithoutUndersamplingSmallOnes() {
        assertEquals(1, MediaAttachmentHelper.computeSampleSize(800, 600, 1024))
        assertEquals(1, MediaAttachmentHelper.computeSampleSize(1500, 1000, 1024))
        assertEquals(2, MediaAttachmentHelper.computeSampleSize(4000, 3000, 1024))
        assertEquals(8, MediaAttachmentHelper.computeSampleSize(8192, 6144, 1024))
    }

    @Test
    fun formatBytesFormatsReadableUnits() {
        assertEquals("512 B", MediaAttachmentHelper.formatBytes(512))
        assertEquals("42 KB", MediaAttachmentHelper.formatBytes(43_000))
        assertEquals("2.5 MB", MediaAttachmentHelper.formatBytes((2.5 * 1024 * 1024).toInt()))
    }
}
