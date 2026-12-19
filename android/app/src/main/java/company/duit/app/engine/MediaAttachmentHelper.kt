package company.duit.app.engine

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Matrix
import android.media.ExifInterface
import android.net.Uri
import android.provider.OpenableColumns
import android.util.Base64
import java.io.ByteArrayOutputStream
import java.util.UUID
import kotlin.math.max
import kotlin.math.roundToInt

sealed interface StagedAttachment {
    val id: String
    val displayName: String
    val byteSize: Int

    data class Image(
        override val id: String,
        override val displayName: String,
        val base64Jpeg: String,
        val thumbnail: Bitmap?,
        override val byteSize: Int
    ) : StagedAttachment

    data class Document(
        override val id: String,
        override val displayName: String,
        val base64Data: String,
        override val byteSize: Int
    ) : StagedAttachment
}

object MediaAttachmentHelper {
    const val MAX_IMAGE_DIM = 1024
    const val MAX_IMAGE_ATTACHMENTS = 4
    const val MAX_DOC_ATTACHMENTS = 3
    const val MAX_DOC_BYTES = 8 * 1024 * 1024
    const val MAX_IMAGE_RAW_BYTES = 10 * 1024 * 1024

    fun stageImageUri(context: Context, uri: Uri): Result<StagedAttachment.Image> = runCatching {
        val resolver = context.contentResolver
        val fileName = resolveDisplayName(context, uri) ?: "Photo"

        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        resolver.openInputStream(uri)?.use { stream ->
            BitmapFactory.decodeStream(stream, null, bounds)
        } ?: error("Couldn't open selected image")

        require(bounds.outWidth > 0 && bounds.outHeight > 0) { "Unsupported image format" }

        val decodeOpts = BitmapFactory.Options().apply {
            inSampleSize = computeSampleSize(bounds.outWidth, bounds.outHeight, MAX_IMAGE_DIM)
        }
        val decoded = resolver.openInputStream(uri)?.use { stream ->
            BitmapFactory.decodeStream(stream, null, decodeOpts)
        } ?: error("Couldn't decode image")

        val orientation = resolver.openInputStream(uri)?.use { stream ->
            runCatching { ExifInterface(stream).getAttributeInt(ExifInterface.TAG_ORIENTATION, ExifInterface.ORIENTATION_NORMAL) }
                .getOrDefault(ExifInterface.ORIENTATION_NORMAL)
        } ?: ExifInterface.ORIENTATION_NORMAL

        val rotated = rotateBitmapForExif(decoded, orientation)
        if (rotated !== decoded) decoded.recycle()

        val encoded = encodeBitmapAsJpeg(rotated, MAX_IMAGE_DIM)
        val thumb = createThumbnail(rotated, 96)
        if (rotated !== thumb) rotated.recycle()

        StagedAttachment.Image(
            id = UUID.randomUUID().toString(),
            displayName = fileName,
            base64Jpeg = encoded.base64,
            thumbnail = thumb,
            byteSize = encoded.byteSize
        )
    }

    fun stageCameraBitmap(bitmap: Bitmap): Result<StagedAttachment.Image> = runCatching {
        val encoded = encodeBitmapAsJpeg(bitmap, MAX_IMAGE_DIM)
        val thumb = createThumbnail(bitmap, 96)
        StagedAttachment.Image(
            id = UUID.randomUUID().toString(),
            displayName = "Camera photo",
            base64Jpeg = encoded.base64,
            thumbnail = thumb,
            byteSize = encoded.byteSize
        )
    }

    fun stageDocumentUri(context: Context, uri: Uri): Result<StagedAttachment.Document> = runCatching {
        val resolver = context.contentResolver
        val fileName = resolveDisplayName(context, uri) ?: "document"
        val rawBytes = resolver.openInputStream(uri)?.use { input ->
            val out = ByteArrayOutputStream()
            val buf = ByteArray(16 * 1024)
            var total = 0
            while (true) {
                val read = input.read(buf)
                if (read <= 0) break
                total += read
                if (total > MAX_DOC_BYTES) {
                    error("File '$fileName' exceeds 8 MB limit")
                }
                out.write(buf, 0, read)
            }
            out.toByteArray()
        } ?: error("Couldn't open '$fileName'")

        require(rawBytes.isNotEmpty()) { "'$fileName' is empty" }
        val b64 = Base64.encodeToString(rawBytes, Base64.NO_WRAP)
        StagedAttachment.Document(
            id = UUID.randomUUID().toString(),
            displayName = fileName,
            base64Data = b64,
            byteSize = rawBytes.size
        )
    }

    private data class EncodedJpeg(val base64: String, val byteSize: Int)

    private fun encodeBitmapAsJpeg(source: Bitmap, maxDim: Int): EncodedJpeg {
        val scaled = scaleDownIfNeeded(source, maxDim)
        val out = ByteArrayOutputStream()
        scaled.compress(Bitmap.CompressFormat.JPEG, 84, out)
        var bytes = out.toByteArray()
        if (bytes.size > 2 * 1024 * 1024) {
            out.reset()
            scaled.compress(Bitmap.CompressFormat.JPEG, 68, out)
            bytes = out.toByteArray()
        }
        if (scaled !== source) scaled.recycle()
        require(bytes.size <= MAX_IMAGE_RAW_BYTES) { "Image is too large after compression" }
        return EncodedJpeg(
            base64 = Base64.encodeToString(bytes, Base64.NO_WRAP),
            byteSize = bytes.size
        )
    }

    private fun scaleDownIfNeeded(bmp: Bitmap, maxDim: Int): Bitmap {
        val longest = max(bmp.width, bmp.height)
        if (longest <= maxDim) return bmp
        val ratio = maxDim.toFloat() / longest.toFloat()
        val w = max(1, (bmp.width * ratio).roundToInt())
        val h = max(1, (bmp.height * ratio).roundToInt())
        return Bitmap.createScaledBitmap(bmp, w, h, true)
    }

    private fun createThumbnail(bmp: Bitmap, targetSize: Int): Bitmap {
        return scaleDownIfNeeded(bmp, targetSize)
    }

    private fun rotateBitmapForExif(bmp: Bitmap, orientation: Int): Bitmap {
        val degrees = when (orientation) {
            ExifInterface.ORIENTATION_ROTATE_90 -> 90f
            ExifInterface.ORIENTATION_ROTATE_180 -> 180f
            ExifInterface.ORIENTATION_ROTATE_270 -> 270f
            else -> return bmp
        }
        val m = Matrix().apply { postRotate(degrees) }
        return Bitmap.createBitmap(bmp, 0, 0, bmp.width, bmp.height, m, true)
    }

    private fun resolveDisplayName(context: Context, uri: Uri): String? {
        if (uri.scheme == "content") {
            runCatching {
                context.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { c ->
                    if (c.moveToFirst()) {
                        val idx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                        if (idx >= 0) return c.getString(idx)
                    }
                }
            }
        }
        return uri.lastPathSegment?.substringAfterLast('/')
    }

    fun computeSampleSize(width: Int, height: Int, maxDim: Int = MAX_IMAGE_DIM): Int {
        var sample = 1
        var w = width
        var h = height
        while (max(w, h) / 2 >= maxDim) {
            sample *= 2
            w /= 2
            h /= 2
        }
        return max(1, sample)
    }

    fun formatBytes(bytes: Int): String {
        return when {
            bytes < 1024 -> "$bytes B"
            bytes < 1024 * 1024 -> "${(bytes / 1024.0).roundToInt()} KB"
            else -> String.format("%.1f MB", bytes / (1024.0 * 1024.0))
        }
    }
}
