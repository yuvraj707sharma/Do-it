package company.duit.app

import company.duit.app.engine.VoiceRecorderHelper
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import java.nio.ByteBuffer
import java.nio.ByteOrder

class VoiceRecorderHelperTest {

    @Test
    fun buildWavBytesProducesValid24kHzMono16BitRiffHeader() {
        val pcm = byteArrayOf(0x01, 0x02, 0x03, 0x04, 0x05, 0x06)
        val wav = VoiceRecorderHelper.buildWavBytes(pcm)

        assertEquals(44 + pcm.size, wav.size)
        assertEquals("RIFF", String(wav, 0, 4, Charsets.US_ASCII))
        assertEquals("WAVE", String(wav, 8, 4, Charsets.US_ASCII))
        assertEquals("fmt ", String(wav, 12, 4, Charsets.US_ASCII))
        assertEquals("data", String(wav, 36, 4, Charsets.US_ASCII))

        val buf = ByteBuffer.wrap(wav).order(ByteOrder.LITTLE_ENDIAN)
        assertEquals(36 + pcm.size, buf.getInt(4))
        assertEquals(16, buf.getInt(16))
        assertEquals(1, buf.getShort(20).toInt())
        assertEquals(1, buf.getShort(22).toInt())
        assertEquals(24_000, buf.getInt(24))
        assertEquals(48_000, buf.getInt(28))
        assertEquals(2, buf.getShort(32).toInt())
        assertEquals(16, buf.getShort(34).toInt())
        assertEquals(pcm.size, buf.getInt(40))
        assertArrayEquals(pcm, wav.copyOfRange(44, wav.size))
    }

    @Test
    fun computeNormalizedRmsClampsQuietAndLoudBuffers() {
        assertEquals(0f, VoiceRecorderHelper.computeNormalizedRms(ShortArray(100), 100), 0.001f)
        val loud = ShortArray(100) { Short.MAX_VALUE }
        val level = VoiceRecorderHelper.computeNormalizedRms(loud, 100)
        assertTrue(level in 0.9f..1.0f)
    }
}
