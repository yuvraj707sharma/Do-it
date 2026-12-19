package company.duit.app.engine

import android.annotation.SuppressLint
import android.media.AudioFormat
import android.media.AudioRecord
import android.media.MediaRecorder
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import java.io.ByteArrayOutputStream
import java.nio.ByteBuffer
import java.nio.ByteOrder
import kotlin.math.sqrt

data class RecordingMeterState(
    val isRecording: Boolean = false,
    val elapsedSeconds: Int = 0,
    val amplitude: Float = 0f,
    val reachedLimit: Boolean = false
)

data class RecordedAudio(
    val wavBytes: ByteArray,
    val durationSeconds: Int
)

/**
 * Records 24kHz 16-bit mono PCM voice notes directly in memory and wraps them in a
 * standard RIFF/WAVE header matching the relay's native ASR format so no transcoding is needed.
 */
class VoiceRecorderHelper {
    private val _meterState = MutableStateFlow(RecordingMeterState())
    val meterState: StateFlow<RecordingMeterState> = _meterState.asStateFlow()

    @Volatile
    private var recordingFlag = false

    @Volatile
    private var cancelledFlag = false

    private var recorderThread: Thread? = null
    private var audioRecord: AudioRecord? = null
    private val pcmLock = Any()
    private var pcmBuffer = ByteArrayOutputStream()
    private var startTimeMs: Long = 0L

    @SuppressLint("MissingPermission")
    fun startRecording(onMaxDurationReached: ((RecordedAudio) -> Unit)? = null): Boolean {
        if (recordingFlag) return false

        val minBuf = AudioRecord.getMinBufferSize(
            SAMPLE_RATE,
            AudioFormat.CHANNEL_IN_MONO,
            AudioFormat.ENCODING_PCM_16BIT
        )
        if (minBuf == AudioRecord.ERROR || minBuf == AudioRecord.ERROR_BAD_VALUE) {
            return false
        }
        val bufferBytes = maxOf(minBuf * 2, 4096)

        val record = try {
            AudioRecord(
                MediaRecorder.AudioSource.MIC,
                SAMPLE_RATE,
                AudioFormat.CHANNEL_IN_MONO,
                AudioFormat.ENCODING_PCM_16BIT,
                bufferBytes
            )
        } catch (_: SecurityException) {
            return false
        } catch (_: IllegalArgumentException) {
            return false
        }

        if (record.state != AudioRecord.STATE_INITIALIZED) {
            record.release()
            return false
        }

        synchronized(pcmLock) {
            pcmBuffer = ByteArrayOutputStream(bufferBytes * 8)
        }
        audioRecord = record
        cancelledFlag = false
        recordingFlag = true
        startTimeMs = System.currentTimeMillis()
        _meterState.value = RecordingMeterState(isRecording = true, elapsedSeconds = 0, amplitude = 0f)

        try {
            record.startRecording()
        } catch (_: IllegalStateException) {
            recordingFlag = false
            record.release()
            audioRecord = null
            _meterState.value = RecordingMeterState()
            return false
        }

        val shortReadBuf = ShortArray(bufferBytes / 2)
        val thread = Thread({
            var autoCompletedAudio: RecordedAudio? = null
            try {
                while (recordingFlag && !cancelledFlag) {
                    val samplesRead = record.read(shortReadBuf, 0, shortReadBuf.size)
                    if (samplesRead > 0) {
                        var hitLimit = false
                        synchronized(pcmLock) {
                            val remaining = MAX_PCM_BYTES - pcmBuffer.size()
                            val writableSamples = minOf(samplesRead, remaining / 2)
                            for (i in 0 until writableSamples) {
                                val s = shortReadBuf[i].toInt()
                                pcmBuffer.write(s and 0xFF)
                                pcmBuffer.write((s ushr 8) and 0xFF)
                            }
                            if (pcmBuffer.size() >= MAX_PCM_BYTES) {
                                hitLimit = true
                            }
                        }

                        val elapsed = ((System.currentTimeMillis() - startTimeMs) / 1000L).toInt()
                        val level = computeNormalizedRms(shortReadBuf, samplesRead)
                        _meterState.value = RecordingMeterState(
                            isRecording = true,
                            elapsedSeconds = elapsed,
                            amplitude = level,
                            reachedLimit = hitLimit || elapsed >= MAX_DURATION_SECONDS
                        )

                        if (hitLimit || elapsed >= MAX_DURATION_SECONDS) {
                            recordingFlag = false
                            val pcm = synchronized(pcmLock) { pcmBuffer.toByteArray() }
                            if (pcm.isNotEmpty() && !cancelledFlag) {
                                autoCompletedAudio = RecordedAudio(
                                    wavBytes = buildWavBytes(pcm),
                                    durationSeconds = elapsed.coerceIn(1, MAX_DURATION_SECONDS)
                                )
                            }
                            break
                        }
                    } else if (samplesRead < 0) {
                        break
                    }
                }
            } finally {
                try {
                    if (record.recordingState == AudioRecord.RECORDSTATE_RECORDING) {
                        record.stop()
                    }
                } catch (_: IllegalStateException) {
                }
                record.release()
                audioRecord = null
                _meterState.value = RecordingMeterState()
            }

            if (autoCompletedAudio != null && onMaxDurationReached != null) {
                onMaxDurationReached(autoCompletedAudio!!)
            }
        }, "duit-voice-recorder")
        recorderThread = thread
        thread.start()
        return true
    }

    fun stopAndGetWav(): RecordedAudio? {
        if (!recordingFlag && recorderThread == null) return null
        val duration = ((System.currentTimeMillis() - startTimeMs) / 1000L).toInt()
            .coerceIn(1, MAX_DURATION_SECONDS)
        recordingFlag = false
        try {
            recorderThread?.join(1200)
        } catch (_: InterruptedException) {
        }
        recorderThread = null
        _meterState.value = RecordingMeterState()

        if (cancelledFlag) return null
        val pcm = synchronized(pcmLock) { pcmBuffer.toByteArray() }
        if (pcm.isEmpty()) return null
        return RecordedAudio(
            wavBytes = buildWavBytes(pcm),
            durationSeconds = duration
        )
    }

    fun cancel() {
        cancelledFlag = true
        recordingFlag = false
        try {
            recorderThread?.join(800)
        } catch (_: InterruptedException) {
        }
        recorderThread = null
        synchronized(pcmLock) {
            pcmBuffer.reset()
        }
        _meterState.value = RecordingMeterState()
    }

    companion object {
        const val SAMPLE_RATE = 24_000
        const val CHANNELS = 1
        const val BITS_PER_SAMPLE = 16
        const val MAX_DURATION_SECONDS = 100
        // 24kHz * 2 bytes * 100s = 4.8MB (< 5MB backend cap even after WAV header)
        const val MAX_PCM_BYTES = SAMPLE_RATE * CHANNELS * (BITS_PER_SAMPLE / 8) * MAX_DURATION_SECONDS

        fun buildWavBytes(
            pcmBytes: ByteArray,
            sampleRate: Int = SAMPLE_RATE,
            channels: Int = CHANNELS,
            bitsPerSample: Int = BITS_PER_SAMPLE
        ): ByteArray {
            val byteRate = sampleRate * channels * (bitsPerSample / 8)
            val blockAlign = channels * (bitsPerSample / 8)
            val totalDataSize = pcmBytes.size
            val chunkSize = 36 + totalDataSize

            val out = ByteArray(44 + totalDataSize)
            val header = ByteBuffer.wrap(out, 0, 44).order(ByteOrder.LITTLE_ENDIAN)
            header.put("RIFF".toByteArray(Charsets.US_ASCII))
            header.putInt(chunkSize)
            header.put("WAVE".toByteArray(Charsets.US_ASCII))
            header.put("fmt ".toByteArray(Charsets.US_ASCII))
            header.putInt(16) // PCM subchunk size
            header.putShort(1.toShort()) // AudioFormat = 1 (PCM)
            header.putShort(channels.toShort())
            header.putInt(sampleRate)
            header.putInt(byteRate)
            header.putShort(blockAlign.toShort())
            header.putShort(bitsPerSample.toShort())
            header.put("data".toByteArray(Charsets.US_ASCII))
            header.putInt(totalDataSize)
            System.arraycopy(pcmBytes, 0, out, 44, totalDataSize)
            return out
        }

        fun computeNormalizedRms(samples: ShortArray, count: Int): Float {
            val usable = minOf(count, samples.size)
            if (usable <= 0) return 0f
            var sumSq = 0.0
            for (i in 0 until usable) {
                val norm = samples[i] / 32768.0
                sumSq += norm * norm
            }
            val rms = sqrt(sumSq / usable).toFloat()
            // Lift normal speech levels into 0..1 visually without clipping.
            return (rms * 4.5f).coerceIn(0f, 1f)
        }
    }
}
