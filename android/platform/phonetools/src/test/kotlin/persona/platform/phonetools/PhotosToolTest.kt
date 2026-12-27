package persona.platform.phonetools

import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.database.Cursor
import android.database.MatrixCursor
import android.net.Uri
import android.provider.MediaStore
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.boolean
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.long
import kotlinx.serialization.json.put
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowContentResolver
import java.time.Instant
import java.time.ZoneId

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PhotosToolTest {
    private val zone = ZoneId.of("UTC")
    private val now = Instant.parse("2026-10-25T12:00:00Z")

    private data class MediaRow(
        val id: Long,
        val mediaType: Int,
        val addedSeconds: Long,
        val takenMillis: Long,
        val width: Int,
        val height: Int,
        val relativePath: String,
        val favorite: Boolean,
        val durationMillis: Long = 0L,
        val sizeBytes: Long? = null,
    )

    private val sampleRows = listOf(
        MediaRow(
            id = 5,
            mediaType = MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE,
            addedSeconds = Instant.parse("2026-10-24T10:00:00Z").epochSecond,
            takenMillis = Instant.parse("2026-10-24T10:00:00Z").toEpochMilli(),
            width = 1170,
            height = 2532,
            relativePath = "Pictures/Screenshots/",
            favorite = true,
            sizeBytes = 512_000L,
        ),
        MediaRow(
            id = 4,
            mediaType = MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO,
            addedSeconds = Instant.parse("2026-10-23T09:00:00Z").epochSecond,
            takenMillis = Instant.parse("2026-10-23T09:00:00Z").toEpochMilli(),
            width = 1920,
            height = 1080,
            relativePath = "DCIM/Camera/",
            favorite = true,
            durationMillis = 12_340L,
            sizeBytes = 4_200_000L,
        ),
        MediaRow(
            id = 3,
            mediaType = MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE,
            addedSeconds = Instant.parse("2026-10-20T08:00:00Z").epochSecond,
            takenMillis = Instant.parse("2026-10-20T08:00:00Z").toEpochMilli(),
            width = 4032,
            height = 3024,
            relativePath = "DCIM/Camera/",
            favorite = false,
            sizeBytes = 2_100_000L,
        ),
        MediaRow(
            id = 2,
            mediaType = MediaStore.Files.FileColumns.MEDIA_TYPE_VIDEO,
            addedSeconds = Instant.parse("2026-10-10T07:00:00Z").epochSecond,
            takenMillis = 0L,
            width = 1280,
            height = 720,
            relativePath = "Movies/",
            favorite = false,
            durationMillis = 5_000L,
            sizeBytes = 1_500_000L,
        ),
        MediaRow(
            id = 1,
            mediaType = MediaStore.Files.FileColumns.MEDIA_TYPE_IMAGE,
            addedSeconds = Instant.parse("2026-09-01T06:00:00Z").epochSecond,
            takenMillis = Instant.parse("2026-09-01T06:00:00Z").toEpochMilli(),
            width = 800,
            height = 600,
            relativePath = "Pictures/Screenshots/",
            favorite = false,
            sizeBytes = null,
        ),
    )

    private fun registerProvider(
        rows: List<MediaRow> = sampleRows,
        onQuery: (projection: Array<out String>?, selection: String?, selectionArgs: Array<out String>?) -> Unit = { _, _, _ -> },
    ): PhotosTool {
        val provider = object : ContentProvider() {
            override fun onCreate() = true
            override fun query(
                uri: Uri,
                projection: Array<out String>?,
                selection: String?,
                selectionArgs: Array<out String>?,
                sortOrder: String?,
            ): Cursor {
                onQuery(projection, selection, selectionArgs)
                val cols = projection ?: arrayOf(
                    MediaStore.MediaColumns._ID,
                    MediaStore.Files.FileColumns.MEDIA_TYPE,
                    MediaStore.MediaColumns.DATE_ADDED,
                    MediaStore.MediaColumns.DATE_TAKEN,
                    MediaStore.MediaColumns.WIDTH,
                    MediaStore.MediaColumns.HEIGHT,
                    MediaStore.MediaColumns.RELATIVE_PATH,
                    MediaStore.MediaColumns.IS_FAVORITE,
                    MediaStore.Video.VideoColumns.DURATION,
                    MediaStore.MediaColumns.SIZE,
                )
                return MatrixCursor(cols).apply {
                    for (row in rows) {
                        addRow(cols.map { col ->
                            when (col) {
                                MediaStore.MediaColumns._ID -> row.id
                                MediaStore.Files.FileColumns.MEDIA_TYPE -> row.mediaType
                                MediaStore.MediaColumns.DATE_ADDED -> row.addedSeconds
                                MediaStore.MediaColumns.DATE_TAKEN -> row.takenMillis
                                MediaStore.MediaColumns.WIDTH -> row.width
                                MediaStore.MediaColumns.HEIGHT -> row.height
                                MediaStore.MediaColumns.RELATIVE_PATH -> row.relativePath
                                MediaStore.MediaColumns.IS_FAVORITE -> if (row.favorite) 1 else 0
                                MediaStore.Video.VideoColumns.DURATION -> row.durationMillis
                                MediaStore.MediaColumns.SIZE -> row.sizeBytes
                                else -> null
                            }
                        }.toTypedArray<Any?>())
                    }
                }
            }

            override fun getType(uri: Uri): String? = null
            override fun insert(uri: Uri, values: ContentValues?): Uri? = null
            override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?) = 0
            override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?) = 0
        }
        ShadowContentResolver.registerProviderInternal(MediaStore.AUTHORITY, provider)
        return PhotosTool(ApplicationProvider.getApplicationContext<Context>(), zone = zone, clock = { now })
    }

    private fun parseBody(result: persona.core.contracts.api.PhoneToolResult): JsonObject =
        Json.parseToJsonElement(result.content.single().jsonObject.getValue("text").jsonPrimitive.content).jsonObject

    @Test fun paginationReturnsWindowFieldsAndAvoidsOverflowAtExtremeOffsets() {
        val tool = registerProvider()

        val page1 = parseBody(tool.recent(buildJsonObject { put("limit", 2); put("offset", 0) }))
        assertEquals(2, page1.getValue("count").jsonPrimitive.int)
        assertEquals(5, page1.getValue("total_count").jsonPrimitive.int)
        assertEquals(0L, page1.getValue("offset").jsonPrimitive.long)
        assertTrue(page1.getValue("has_more").jsonPrimitive.boolean)
        assertEquals(2L, page1.getValue("next_offset").jsonPrimitive.long)
        assertTrue(page1.containsKey("access"))
        assertEquals(listOf("image:5", "video:4"), page1.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })

        val page2 = parseBody(tool.recent(buildJsonObject { put("limit", 2); put("offset", 2) }))
        assertEquals(2, page2.getValue("count").jsonPrimitive.int)
        assertEquals(5, page2.getValue("total_count").jsonPrimitive.int)
        assertTrue(page2.getValue("has_more").jsonPrimitive.boolean)
        assertEquals(4L, page2.getValue("next_offset").jsonPrimitive.long)
        assertEquals(listOf("image:3", "video:2"), page2.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })

        val lastPage = parseBody(tool.recent(buildJsonObject { put("limit", 2); put("offset", 4) }))
        assertEquals(1, lastPage.getValue("count").jsonPrimitive.int)
        assertEquals(5, lastPage.getValue("total_count").jsonPrimitive.int)
        assertFalse(lastPage.getValue("has_more").jsonPrimitive.boolean)
        assertNull(lastPage["next_offset"])
        assertEquals(listOf("image:1"), lastPage.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })

        for (extremeOffset in listOf(Int.MAX_VALUE.toLong(), Int.MAX_VALUE.toLong() - 5, Long.MAX_VALUE, Long.MAX_VALUE - 5)) {
            val pastEnd = parseBody(tool.recent(buildJsonObject { put("limit", 20); put("offset", extremeOffset) }))
            assertEquals(0, pastEnd.getValue("count").jsonPrimitive.int)
            assertEquals(5, pastEnd.getValue("total_count").jsonPrimitive.int)
            assertEquals(extremeOffset, pastEnd.getValue("offset").jsonPrimitive.long)
            assertFalse(pastEnd.getValue("has_more").jsonPrimitive.boolean)
            assertNull(pastEnd["next_offset"])
            assertTrue(pastEnd.getValue("assets").jsonArray.isEmpty())
            assertTrue(pastEnd.getValue("note").jsonPrimitive.content.contains("past the end"))
        }
    }

    @Test fun filtersByMediaTypeFavoritesDateWindowDaysScreenshotsAndIncludeSize() {
        var lastProjection: List<String> = emptyList()
        var lastSelection = ""
        val tool = registerProvider { projection, selection, _ ->
            lastProjection = projection?.toList().orEmpty()
            lastSelection = selection.orEmpty()
        }

        val videos = parseBody(tool.recent(buildJsonObject { put("media_type", "video") }))
        assertEquals(listOf("video:4", "video:2"), videos.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })
        assertEquals(2, videos.getValue("total_count").jsonPrimitive.int)
        assertFalse(lastProjection.contains(MediaStore.MediaColumns.SIZE))
        assertNull(videos.getValue("assets").jsonArray.first().jsonObject["file_bytes"])

        val favoriteImagesWithSize = parseBody(tool.recent(buildJsonObject {
            put("media_type", "image")
            put("favorites_only", true)
            put("include_size", true)
        }))
        assertTrue(lastProjection.contains(MediaStore.MediaColumns.SIZE))
        assertTrue(lastSelection.contains("${MediaStore.MediaColumns.IS_FAVORITE} = 1"))
        assertEquals(1, favoriteImagesWithSize.getValue("total_count").jsonPrimitive.int)
        val favRow = favoriteImagesWithSize.getValue("assets").jsonArray.single().jsonObject
        assertEquals("image:5", favRow.getValue("id").jsonPrimitive.content)
        assertEquals(512_000L, favRow.getValue("file_bytes").jsonPrimitive.long)

        val dateWindow = parseBody(tool.recent(buildJsonObject {
            put("from", "2026-10-15T00:00:00Z")
            put("to", "2026-10-23T23:59:59Z")
        }))
        assertEquals(listOf("video:4", "image:3"), dateWindow.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })
        assertEquals(2, dateWindow.getValue("total_count").jsonPrimitive.int)

        val recentDays = parseBody(tool.recent(buildJsonObject { put("days", 10) }))
        assertEquals(listOf("image:5", "video:4", "image:3"), recentDays.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })

        val screenshots = parseBody(tool.recent(buildJsonObject { put("screenshots_only", true) }))
        assertEquals(listOf("image:5", "image:1"), screenshots.getValue("assets").jsonArray.map { it.jsonObject.getValue("id").jsonPrimitive.content })
    }

    @Test fun rejectsUnsupportedAlbumIdAndInvalidFilterArgumentsWithoutQueryingAllPhotos() {
        var queried = false
        val tool = registerProvider { _, _, _ -> queried = true }

        val albumFailure = runCatching {
            tool.recent(buildJsonObject { put("album_id", "album-123") })
        }.exceptionOrNull() as? PhoneToolFailure
        assertEquals(PhoneToolFailure.Kind.Unavailable, albumFailure?.kind)
        assertTrue(albumFailure?.message.orEmpty().contains("album_id"))
        assertFalse("must not query MediaStore when album_id is rejected", queried)

        val invalidCases = listOf(
            buildJsonObject { put("offset", -1) },
            buildJsonObject { put("offset", "2") },
            buildJsonObject { put("days", 0) },
            buildJsonObject { put("media_type", "audio") },
            buildJsonObject { put("from", "not-a-date") },
            buildJsonObject { put("to", "not-a-date") },
            buildJsonObject { put("from", "2026-10-25T00:00:00Z"); put("to", "2026-10-20T00:00:00Z") },
        )
        for (args in invalidCases) {
            val failure = runCatching { tool.recent(args) }.exceptionOrNull() as? PhoneToolFailure
            assertEquals("expected InvalidArgument for $args", PhoneToolFailure.Kind.InvalidArgument, failure?.kind)
        }
        assertFalse("must not query MediaStore on invalid arguments", queried)
    }

    @Test fun paginationWindowGuardHandlesExtremeBoundaryValues() {
        val nearMax = PhotosPaginationWindow(totalCount = 50, offset = Long.MAX_VALUE - 5, returnedCount = 10)
        assertFalse(nearMax.hasMore)
        assertNull(nearMax.nextOffset)

        val atMax = PhotosPaginationWindow(totalCount = 50, offset = Long.MAX_VALUE, returnedCount = 0)
        assertFalse(atMax.hasMore)
        assertNull(atMax.nextOffset)
    }
}
