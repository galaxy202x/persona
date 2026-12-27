package persona.platform.phonetools

import android.Manifest.permission.READ_MEDIA_IMAGES
import android.content.ContentUris
import android.content.Context
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.ImageDecoder
import android.os.Build
import android.os.CancellationSignal
import android.provider.MediaStore
import android.util.Size
import persona.core.contracts.api.PhoneToolResult
import kotlinx.serialization.json.*
import java.io.ByteArrayOutputStream
import java.time.Instant
import java.time.ZoneId
import kotlin.math.floor
import kotlin.math.roundToInt

internal enum class PhotosMediaFilter { Image, Video }

internal data class PhotosPaginationWindow(val totalCount: Int, val offset: Long, val returnedCount: Int) {
    val hasMore: Boolean
        get() {
            val safeTotal = totalCount.coerceAtLeast(0).toLong()
            val safeOffset = offset.coerceAtLeast(0L)
            val safeReturned = returnedCount.coerceAtLeast(0).toLong()
            return safeOffset < safeTotal && safeReturned < safeTotal - safeOffset
        }

    val nextOffset: Long?
        get() = if (hasMore) offset.coerceAtLeast(0L) + returnedCount.coerceAtLeast(0).toLong() else null
}

internal data class PhotosRecentQuery(
    val limit: Int,
    val offset: Long,
    val days: Int?,
    val screenshotsOnly: Boolean,
    val mediaType: PhotosMediaFilter?,
    val favoritesOnly: Boolean,
    val from: Instant?,
    val to: Instant?,
    val includeSize: Boolean,
) {
    companion object {
        private const val DEFAULT_LIMIT = 20
        private const val MAX_LIMIT = 100
        private const val MAX_DAYS = 3650

        fun parse(args: JsonObject, zone: ZoneId = ZoneId.systemDefault()): PhotosRecentQuery {
            val limit = args.int("limit", DEFAULT_LIMIT, 1, MAX_LIMIT)
            val offset = parseNonNegativeLong(args["offset"], "offset must be an integer >= 0") ?: 0L
            val days = parsePositiveDays(args["days"])
            val screenshotsOnly = args.bool("screenshots_only")

            val rawAlbum = args["album_id"]
            if (rawAlbum != null && rawAlbum !is JsonNull) {
                val albumId = (rawAlbum as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()
                    ?: invalid("album_id must be a string")
                if (albumId.isNotEmpty()) {
                    unavailable("album_id filtering is unsupported on Android; omit album_id to list photos across the Android library.")
                }
            }

            val mediaType = when (val rawType = args["media_type"]) {
                null, is JsonNull -> null
                else -> {
                    val str = (rawType as? JsonPrimitive)?.takeIf { it.isString }?.content?.trim()?.lowercase()
                    when (str) {
                        "image" -> PhotosMediaFilter.Image
                        "video" -> PhotosMediaFilter.Video
                        else -> invalid("media_type must be \"image\" or \"video\"")
                    }
                }
            }

            val favoritesOnly = args.bool("favorites_only")
            val from = parseOptionalTime(args, "from", zone)
            val to = parseOptionalTime(args, "to", zone)
            if (from != null && to != null && from.isAfter(to)) {
                invalid("from must be before or equal to to")
            }
            val includeSize = args.bool("include_size")

            return PhotosRecentQuery(
                limit = limit,
                offset = offset,
                days = days,
                screenshotsOnly = screenshotsOnly,
                mediaType = mediaType,
                favoritesOnly = favoritesOnly,
                from = from,
                to = to,
                includeSize = includeSize,
            )
        }

        private fun parseNonNegativeLong(element: JsonElement?, message: String): Long? {
            if (element == null || element is JsonNull) return null
            val primitive = (element as? JsonPrimitive)?.takeUnless { it.isString } ?: invalid(message)
            val value = primitive.longOrNull ?: primitive.doubleOrNull
                ?.takeIf { it.isFinite() && it == floor(it) && it >= 0.0 && it < Long.MAX_VALUE.toDouble() }
                ?.toLong()
                ?: invalid(message)
            if (value < 0L) invalid(message)
            return value
        }

        private fun parsePositiveDays(element: JsonElement?): Int? {
            if (element == null || element is JsonNull) return null
            val primitive = (element as? JsonPrimitive)?.takeUnless { it.isString }
                ?: invalid("days must be an integer >= 1")
            val value = primitive.longOrNull ?: primitive.doubleOrNull
                ?.takeIf { it.isFinite() && it == floor(it) && it >= 1.0 && it < Long.MAX_VALUE.toDouble() }
                ?.toLong()
                ?: invalid("days must be an integer >= 1")
            if (value < 1L) invalid("days must be an integer >= 1")
            return value.coerceAtMost(MAX_DAYS.toLong()).toInt()
        }

        private fun parseOptionalTime(args: JsonObject, key: String, zone: ZoneId): Instant? {
            val element = args[key] ?: return null
            if (element is JsonNull) return null
            val raw = (element as? JsonPrimitive)?.takeIf { it.isString }?.content
                ?: invalid("$key must be an ISO 8601 date string")
            return parseTime(raw, zone)
        }
    }
}

/**
 * phone_photos_recent / phone_photo_get on the gallery (MediaStore), answering as the iOS app's PhotosTool does. Ids are
 * `image:<row>` / `video:<row>`. Without ACCESS_MEDIA_LOCATION Android hides where a photo was taken: rows carry no
 * `location`.
 */
internal class PhotosTool(
    private val context: Context,
    private val zone: ZoneId = ZoneId.systemDefault(),
    private val clock: () -> Instant = Instant::now,
) {
    private val resolver = context.contentResolver
    private val collection = MediaStore.Files.getContentUri(MediaStore.VOLUME_EXTERNAL)

    fun recent(args: JsonObject): PhoneToolResult {
        val query = PhotosRecentQuery.parse(args, zone)
        val selection = StringBuilder()
        val values = mutableListOf<String>()
        when (query.mediaType) {
            PhotosMediaFilter.Image -> {
                selection.append("${MediaStore.Files.FileColumns.MEDIA_TYPE} = ?")
                values += MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE.toString()
            }
            PhotosMediaFilter.Video -> {
                selection.append("${MediaStore.Files.FileColumns.MEDIA_TYPE} = ?")
                values += MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO.toString()
            }
            null -> {
                selection.append("(${MediaStore.Files.FileColumns.MEDIA_TYPE} = ? OR ${MediaStore.Files.FileColumns.MEDIA_TYPE} = ?)")
                values += MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE.toString()
                values += MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO.toString()
            }
        }
        val daysCutoffSeconds = query.days?.let { clock().minusSeconds(it * 86_400L).epochSecond }
        if (daysCutoffSeconds != null) {
            selection.append(" AND ${MediaStore.MediaColumns.DATE_ADDED} >= ?")
            values += daysCutoffSeconds.toString()
        }
        if (query.favoritesOnly) {
            selection.append(" AND ${MediaStore.MediaColumns.IS_FAVORITE} = 1")
        }

        val projection = buildList {
            add(MediaStore.MediaColumns._ID)
            add(MediaStore.Files.FileColumns.MEDIA_TYPE)
            add(MediaStore.MediaColumns.DATE_ADDED)
            add(MediaStore.MediaColumns.DATE_TAKEN)
            add(MediaStore.MediaColumns.WIDTH)
            add(MediaStore.MediaColumns.HEIGHT)
            add(MediaStore.MediaColumns.RELATIVE_PATH)
            add(MediaStore.MediaColumns.IS_FAVORITE)
            add(MediaStore.Video.VideoColumns.DURATION)
            if (query.includeSize) add(MediaStore.MediaColumns.SIZE)
        }.toTypedArray()

        var matchedCount = 0
        val rows = mutableListOf<JsonObject>()
        resolver.query(
            collection,
            projection,
            selection.toString(),
            values.toTypedArray(),
            "${MediaStore.MediaColumns.DATE_ADDED} DESC, ${MediaStore.MediaColumns._ID} DESC",
        )?.use { cursor ->
            val sizeColumn = if (query.includeSize) cursor.getColumnIndex(MediaStore.MediaColumns.SIZE) else -1
            while (cursor.moveToNext()) {
                val mediaType = cursor.getInt(1)
                val video = mediaType == MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO
                val image = mediaType == MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE
                if (!image && !video) continue
                if (query.mediaType == PhotosMediaFilter.Image && !image) continue
                if (query.mediaType == PhotosMediaFilter.Video && !video) continue
                val addedSeconds = cursor.getLong(2)
                if (daysCutoffSeconds != null && addedSeconds < daysCutoffSeconds) continue
                val createdAt = created(cursor.getLong(3), addedSeconds)
                if (query.from != null && createdAt.isBefore(query.from)) continue
                if (query.to != null && createdAt.isAfter(query.to)) continue
                val favorite = cursor.getInt(7) != 0
                if (query.favoritesOnly && !favorite) continue
                val screenshot = !video && isScreenshot(cursor.getString(6))
                if (query.screenshotsOnly && !screenshot) continue
                if (matchedCount.toLong() >= query.offset && rows.size < query.limit) {
                    val fileBytes = if (sizeColumn >= 0 && !cursor.isNull(sizeColumn)) {
                        cursor.getLong(sizeColumn).takeIf { it > 0L }
                    } else {
                        null
                    }
                    rows += buildJsonObject {
                        put("id", "${if (video) "video" else "image"}:${cursor.getLong(0)}")
                        put("created", iso(createdAt, zone))
                        put("type", if (video) "video" else "image")
                        put("width", cursor.getInt(4)); put("height", cursor.getInt(5))
                        put("favorite", favorite)
                        if (screenshot) put("subtypes", buildJsonArray { add("screenshot") })
                        if (video) put("duration_seconds", (cursor.getLong(8) / 100.0).roundToInt() / 10.0)
                        if (fileBytes != null) put("file_bytes", fileBytes)
                    }
                }
                matchedCount++
            }
        } ?: unavailable("照片库暂不可用 / The photo library is not available on this phone.")  // i18n-ignore: tool result for the model

        val window = PhotosPaginationWindow(totalCount = matchedCount, offset = query.offset, returnedCount = rows.size)
        return PhoneToolResult.text(buildJsonObject {
            put("count", rows.size)
            put("total_count", window.totalCount)
            put("offset", window.offset)
            put("has_more", window.hasMore)
            window.nextOffset?.let { put("next_offset", it) }
            put("access", if (limitedAccess()) "limited" else "full")
            put("assets", JsonArray(rows))
            if (rows.isEmpty()) {
                val note = when {
                    window.totalCount > 0 && query.offset >= window.totalCount.toLong() ->
                        "Offset ${query.offset} is past the end of ${window.totalCount} matching assets."
                    query.screenshotsOnly -> "No screenshots matched. Try without screenshots_only."
                    else -> "No photos matched. The user may have granted access to only some photos."
                }
                put("note", note)
            }
        }.toString())
    }

    fun get(args: JsonObject): PhoneToolResult {
        val id = args.text("id") ?: invalid("id is required")
        val max = args.int("max_size", 1280, 256, 2048)
        val (kind, row) = parsePhotoId(id) ?: invalid("no photo with id \"$id\"; call phone_photos_recent for current ids")
        val video = kind == "video"
        val uri = ContentUris.withAppendedId(if (video) MediaStore.Video.Media.EXTERNAL_CONTENT_URI else MediaStore.Images.Media.EXTERNAL_CONTENT_URI, row)
        var original: Triple<Instant, Int, Int>? = null
        resolver.query(uri, arrayOf(MediaStore.MediaColumns.DATE_ADDED, MediaStore.MediaColumns.DATE_TAKEN,
            MediaStore.MediaColumns.WIDTH, MediaStore.MediaColumns.HEIGHT), null, null, null)?.use { cursor ->
            if (cursor.moveToFirst()) original = Triple(created(cursor.getLong(1), cursor.getLong(0)), cursor.getInt(2), cursor.getInt(3))
        }
        val (taken, width, height) = original ?: invalid("no photo with id \"$id\"; call phone_photos_recent for current ids")
        // A video gives its preview frame (iOS answers videos with an error; a frame is more use to the model).
        val decoded = if (video) resolver.loadThumbnail(uri, Size(max, max), CancellationSignal()) else {
            ImageDecoder.decodeBitmap(ImageDecoder.createSource(resolver, uri)) { decoder, info, _ ->
                val ratio = minOf(1.0, max.toDouble() / maxOf(info.size.width, info.size.height))
                decoder.setTargetSize(maxOf(1, (info.size.width * ratio).toInt()), maxOf(1, (info.size.height * ratio).toInt()))
                decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
            }
        }
        val ratio = minOf(1.0, max.toDouble() / maxOf(decoded.width, decoded.height))
        val bitmap = if (ratio < 1) Bitmap.createScaledBitmap(decoded,
            maxOf(1, (decoded.width * ratio).toInt()), maxOf(1, (decoded.height * ratio).toInt()), true) else decoded
        try {
            val bytes = ByteArrayOutputStream().use { output ->
                if (!bitmap.compress(Bitmap.CompressFormat.JPEG, JPEG_QUALITY, output)) {
                    unavailable("无法编码这张照片 / Could not encode the photo as JPEG")  // i18n-ignore: tool result for the model
                }
                output.toByteArray()
            }
            return PhoneToolResult(buildJsonArray {
                add(buildJsonObject { put("type", "text"); put("text", buildJsonObject {
                    put("id", id); put("created", iso(taken))
                    put("width", if (width > 0) width else decoded.width); put("height", if (height > 0) height else decoded.height)
                    put("returned_width", bitmap.width); put("returned_height", bitmap.height); put("bytes", bytes.size)
                    if (video) put("video_preview", true)
                }.toString()) })
                add(jpegContent(bytes))
            })
        } finally { if (bitmap !== decoded) bitmap.recycle(); decoded.recycle() }
    }

    /** Android 14 lets the user share only some photos: then only READ_MEDIA_VISUAL_USER_SELECTED is held. */
    private fun limitedAccess(): Boolean = Build.VERSION.SDK_INT >= 34 &&
        context.checkSelfPermission(READ_MEDIA_IMAGES) != PackageManager.PERMISSION_GRANTED

    private companion object { const val JPEG_QUALITY = 70 } // iOS 0.7
}

/** When it was taken (DATE_TAKEN, milliseconds) or else added (DATE_ADDED, seconds). */
private fun created(takenMillis: Long, addedSeconds: Long): Instant =
    if (takenMillis > 0) Instant.ofEpochMilli(takenMillis) else Instant.ofEpochSecond(addedSeconds)

/** `image:<row>` / `video:<row>`; null for anything else. */
internal fun parsePhotoId(id: String): Pair<String, Long>? {
    val match = Regex("(image|video):([0-9]+)").matchEntire(id.trim()) ?: return null
    return match.groupValues[2].toLongOrNull()?.let { match.groupValues[1] to it }
}

/** A photo in a screenshots folder (Screenshots, or the Chinese-named screenshot folders some Chinese ROMs use). */
internal fun isScreenshot(path: String?): Boolean =
    path != null && (path.contains("screenshot", true) || path.contains("截屏") || path.contains("截图"))  // i18n-ignore: matches folder names of Chinese phones

/**
 * The image block of a tool result. The hub reads `mime_type` (proto.Content); with `mimeType` it forwarded the
 * picture to Claude without a media type, so Claude never saw it.
 */
internal fun jpegContent(bytes: ByteArray): JsonObject = buildJsonObject {
    put("type", "image"); put("data", java.util.Base64.getEncoder().encodeToString(bytes)); put("mime_type", "image/jpeg")
}
