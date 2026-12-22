package persona.core.contracts

import java.net.URI
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

/** Hub hello capability announcing every manager supports persisting and serving private to-do images (#11084). */
const val TODO_IMAGES_FEATURE = "todo_images"

/** Manager-enforced per-image decoded byte limit (1 MiB; server/internal/assistant/todo_images.go). */
const val TODO_IMAGE_MAX_BYTES = 1024 * 1024

/** Manager-enforced long-side pixel limit (4096 px; server/internal/assistant/todo_images.go). */
const val TODO_IMAGE_MAX_SIDE = 4096

/** Maximum number of images attached to one to-do (kb.MaxPhotos = 50; web TODO_IMAGE_LIMIT). */
const val TODO_IMAGE_MAX_COUNT = 50

/** Maximum source file bytes read before refusing to decode (64 MiB; web MAX_PICTURE_SOURCE). */
const val TODO_IMAGE_MAX_SOURCE_BYTES = 64L * 1024L * 1024L

/** Maximum source pixels decoded to guard against decompression bombs (50 MP; web TODO_IMAGE_SOURCE_PIXELS). */
const val TODO_IMAGE_MAX_SOURCE_PIXELS = 50_000_000L

/**
 * Private image metadata carried on a [Todo] (`GET /api/v1/todos`, #11084).
 * Never contains raw bytes or local paths; private bytes are read separately from [url].
 */
@Serializable
data class TodoImage(
    val id: String,
    val mime: String = "",
    val width: Int = 0,
    val height: Int = 0,
    val url: String = "",
    val name: String = "",
    val size: Int = 0,
)

/**
 * Additive image payload sent on `POST /api/v1/todos` (`images` field, #11084).
 * [data] is standard Base64 of a validated PNG or JPEG within [TODO_IMAGE_MAX_BYTES] and [TODO_IMAGE_MAX_SIDE].
 */
@Serializable
data class TodoImageUpload(
    val id: String,
    val mime: String,
    val data: String,
    val name: String = "",
)

/** One read-only causal audit event returned by `GET /api/v1/todos/{id}/trace` (#16433). */
@Serializable
data class TodoCausalTraceEvent(
    val id: String = "",
    val at: String = "",
    val category: String = "",
    val kind: String = "",
    val summary: String = "",
    val ref: String? = null,
    val url: String? = null,
)

/** Response returned by `GET /api/v1/todos/{id}/trace` (#16433). */
@Serializable
data class TodoCausalTraceResponse(
    @SerialName("todo_id") val todoId: String = "",
    val title: String = "",
    val events: List<TodoCausalTraceEvent> = emptyList(),
    val count: Int = 0,
)

/** Thrown when a client attempts to read or attach to-do images on a hub without `todo_images` support. */
class TodoImagesUnsupportedException(
    message: String = "To-do images unavailable",
) : UnsupportedOperationException(message)

/**
 * Thrown when `POST /api/v1/todos` created a to-do without persisting the requested images
 * (for example against an older manager that ignored the `images` field).
 */
class TodoImagesNotSavedException(
    val cleanupFailed: Boolean,
    message: String,
) : IllegalStateException(message)

/**
 * Validates that [image] points strictly to the owning task's or to-do's expected private media route for [todoId],
 * returning the relative `/api/v1/...` path without a query (or null when [image.url] does not match).
 *
 * Mirrors Web `taskImagePath` (`web/src/features/tasks/api.ts`) and Android
 * `CoreTaskDetailFormatting.validTaskImagePath`: a blank URL denotes the Core `/tasks` route, surrounding whitespace
 * is ignored, and a query suffix (such as the manager selector) is ignored after the validated path.
 */
fun storedTodoImagePath(todoId: String, image: TodoImage): String? {
    if (todoId.isBlank() || image.id.isBlank()) return null
    val encodedTodo = encodeTodoPathSegment(todoId)
    val encodedImage = encodeTodoPathSegment(image.id)
    val expectedTasks = "/api/v1/tasks/$encodedTodo/images/$encodedImage"
    val expectedTodos = "/api/v1/todos/$encodedTodo/images/$encodedImage"
    val raw = image.url.trim()
    if (raw.isEmpty()) return expectedTasks
    val bare = raw.substringBefore('?')
    return if (bare == expectedTasks || bare == expectedTodos) bare else null
}

/**
 * Percent-encodes one URI path segment using RFC 3986 unreserved characters (matching JS `encodeURIComponent`
 * and Go `url.PathEscape` for todo/image IDs).
 */
internal fun encodeTodoPathSegment(raw: String): String {
    val bytes = raw.toByteArray(Charsets.UTF_8)
    val sb = StringBuilder(bytes.size)
    for (byte in bytes) {
        val c = byte.toInt() and 0xFF
        val unreserved = (c in 'A'.code..'Z'.code) ||
            (c in 'a'.code..'z'.code) ||
            (c in '0'.code..'9'.code) ||
            c == '-'.code || c == '_'.code || c == '.'.code || c == '~'.code
        if (unreserved) {
            sb.append(c.toChar())
        } else {
            sb.append('%')
            sb.append(HEX[c ushr 4])
            sb.append(HEX[c and 0x0F])
        }
    }
    return sb.toString()
}

private val HEX = "0123456789ABCDEF".toCharArray()

/**
 * Returns a safe external `http://` or `https://` URL for a causal trace event, rejecting userinfo (`@` in authority),
 * backslash confusion (`\`), control/whitespace characters, or non-HTTP(S) schemes.
 * Mirrors Web `safeTraceUrl` / `safeWebURL` (`TodoCausalTraceSection.test.tsx`).
 */
fun safeCausalTraceUrl(raw: String?): String? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty()) return null
    if (trimmed.any { it == '\\' || it.code <= 0x20 || it.code == 0x7F }) return null
    val lower = trimmed.lowercase()
    val schemeLen = when {
        lower.startsWith("https://") -> 8
        lower.startsWith("http://") -> 7
        else -> return null
    }
    val rest = trimmed.substring(schemeLen)
    val endAuthority = rest.indexOfFirst { it == '/' || it == '?' || it == '#' }
    val authority = if (endAuthority < 0) rest else rest.substring(0, endAuthority)
    if (authority.isEmpty() || '@' in authority) return null
    val parsed = runCatching { URI(trimmed) }.getOrNull() ?: return null
    val scheme = parsed.scheme?.lowercase()
    if (scheme != "http" && scheme != "https") return null
    if (parsed.rawUserInfo != null || parsed.host.isNullOrBlank()) return null
    return trimmed
}

/** Maximum number of visual-evidence screenshots rendered per decision card across clients (#38512). */
const val MAX_DECISION_VISUAL_SCREENSHOTS = 4

/** Maximum raw length of a decision visual-evidence image path (aligned with Web). */
private const val MAX_DECISION_IMAGE_PATH_LEN = 2048
private const val MAX_SAFE_DECISION_IMAGE_INDEX = 9_007_199_254_740_991L

/**
 * Validated relative Hub media route for a decision card's visual-evidence screenshot (#38512).
 */
data class ParsedDecisionImagePath(
    val domain: String,
    val todoId: String,
    val imageId: String,
    val manager: String? = null,
    val path: String,
)

private val DECISION_IMAGE_ID_RE = Regex("^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")
private val DECISION_IMAGE_PATH_RE = Regex(
    "^/api/v1/(tasks|todos)/([^/]+)/images/(decision-([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\\.([0-9]{1,9}))?Z-(0|[1-9][0-9]*))$",
)
private val DECISION_MANAGER_QUERY_RE = Regex("^manager=([a-z][a-z0-9-]{0,31})$")

/**
 * Validates that [raw] is a strict Hub-relative decision screenshot path belonging to [expectedTodoId]:
 * `/api/v1/(tasks|todos)/<todoId>/images/decision-<RFC3339Nano>-<index>(?manager=<id>)?`.
 * Rejects absolute URLs, traversal segments, foreign or malformed todo IDs, unknown query parameters,
 * non-ASCII digits, overflowing indexes, and invalid timestamps.
 * Mirrors Web `parseDecisionImagePath` (`web/src/views/assistant/DecisionVisualEvidence.tsx`).
 */
fun parseDecisionImagePath(raw: String?, expectedTodoId: String): ParsedDecisionImagePath? {
    val trimmed = raw?.trim().orEmpty()
    if (trimmed.isEmpty() || trimmed.length > MAX_DECISION_IMAGE_PATH_LEN) return null
    if (!DECISION_IMAGE_ID_RE.matches(expectedTodoId)) return null
    if (trimmed.contains("//") || trimmed.any { it == '\\' || it == '#' || it.code <= 0x20 || it.code == 0x7F }) {
        return null
    }
    val qIndex = trimmed.indexOf('?')
    val pathPart: String
    val manager: String?
    if (qIndex >= 0) {
        if (trimmed.indexOf('?', qIndex + 1) >= 0) return null
        pathPart = trimmed.substring(0, qIndex)
        val query = trimmed.substring(qIndex + 1)
        val managerMatch = DECISION_MANAGER_QUERY_RE.matchEntire(query) ?: return null
        manager = managerMatch.groupValues[1]
    } else {
        pathPart = trimmed
        manager = null
    }
    val match = DECISION_IMAGE_PATH_RE.matchEntire(pathPart) ?: return null
    val domain = match.groupValues[1]
    val encodedTodoSegment = match.groupValues[2]
    val imageId = match.groupValues[3]
    val decodedTodo = decodeTodoPathSegmentStrict(encodedTodoSegment) ?: return null
    if (!DECISION_IMAGE_ID_RE.matches(decodedTodo) || decodedTodo != expectedTodoId) return null

    val year = match.groupValues[4].toIntOrNull() ?: return null
    val month = match.groupValues[5].toIntOrNull() ?: return null
    val day = match.groupValues[6].toIntOrNull() ?: return null
    val hour = match.groupValues[7].toIntOrNull() ?: return null
    val minute = match.groupValues[8].toIntOrNull() ?: return null
    val second = match.groupValues[9].toIntOrNull() ?: return null
    if (!isValidUtcDateTime(year, month, day, hour, minute, second)) return null

    val index = match.groupValues[11].toLongOrNull() ?: return null
    if (index < 0L || index > MAX_SAFE_DECISION_IMAGE_INDEX) return null

    return ParsedDecisionImagePath(
        domain = domain,
        todoId = expectedTodoId,
        imageId = imageId,
        manager = manager,
        path = trimmed,
    )
}

private fun decodeTodoPathSegmentStrict(segment: String): String? {
    if (segment.isEmpty() || segment == "." || segment == "..") return null
    val out = ByteArray(segment.length)
    var outLen = 0
    var i = 0
    while (i < segment.length) {
        val ch = segment[i]
        if (ch == '%') {
            if (i + 2 >= segment.length) return null
            val hi = hexNibble(segment[i + 1])
            val lo = hexNibble(segment[i + 2])
            if (hi < 0 || lo < 0) return null
            val b = (hi shl 4) or lo
            // Reject encoded path separators or NUL bytes.
            if (b == 0 || b == '/'.code || b == '\\'.code) return null
            out[outLen++] = b.toByte()
            i += 3
        } else {
            val code = ch.code
            if (code > 0x7F || code <= 0x20 || code == 0x7F) return null
            out[outLen++] = code.toByte()
            i += 1
        }
    }
    val decoded = out.copyOf(outLen).toString(Charsets.UTF_8)
    if (decoded == "." || decoded == "..") return null
    return decoded
}

private fun hexNibble(ch: Char): Int = when (ch) {
    in '0'..'9' -> ch - '0'
    in 'a'..'f' -> ch - 'a' + 10
    in 'A'..'F' -> ch - 'A' + 10
    else -> -1
}

private fun isValidUtcDateTime(year: Int, month: Int, day: Int, hour: Int, minute: Int, second: Int): Boolean {
    if (year < 1970 || month !in 1..12 || hour !in 0..23 || minute !in 0..59 || second !in 0..59) return false
    val maxDay = when (month) {
        1, 3, 5, 7, 8, 10, 12 -> 31
        4, 6, 9, 11 -> 30
        2 -> if ((year % 4 == 0 && year % 100 != 0) || year % 400 == 0) 29 else 28
        else -> return false
    }
    return day in 1..maxDay
}
