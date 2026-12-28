package persona.core.contracts

import java.util.Locale

/** Rolling-upgrade contracts for baseline 39a706a338. Keep legacy names out of product code and copy. */
object ProtocolCompatibility {
    const val CAPABILITY = "persona_contracts_v1"
    val pairingMasterKeyUris = listOf("android-keystore://persona.hub-data.master", "android-keystore://jarvis.hub-data.master")
    const val LEGACY_PANE_PREFERENCES = "jarvis-panes"
    const val LEGACY_WEB_TOKEN_KEY = "jarvis.token"
    const val LEGACY_WEB_TOKEN_ID_KEY = "jarvis.tokenId"
    fun legacyPaneKey(key: String) = if (key == "split.persona") "split.jarvis" else key
    fun isUpdateAPK(name: String) = name.endsWith(".apk") && (name.startsWith("persona-update-") || name.startsWith("jarvis-update-"))
    val phoneConfirmationActions = setOf("persona.phone.confirm", "jarvis.phone.confirm")
    val appSchemes = setOf("persona", "jarvis")
    val personaServers = setOf("persona", "jarvis")
    val legacyBuiltins = setOf("jarvis", "jarvis-circuit", "jarvis-pixel", "jarvis-facet", "jarvis-blob")
    val contextTag = Regex("<(?:persona|jarvis)-context\\b([^>]*)>([\\s\\S]*?)</(?:persona|jarvis)-context>")
    val contextBlock = Regex("${contextTag.pattern}\\s*")
    val leadContext = Regex("^\\s*<(?:persona|jarvis)-context\\b[^>]*>[\\s\\S]*?</(?:persona|jarvis)-context>")
    val contextClosingTag = Regex("<(\\s*/\\s*(?:persona|jarvis)-context\\s*>)", RegexOption.IGNORE_CASE)
    val contextTagPrefix = Regex("<(\\s*/?\\s*(?:persona|jarvis)-context\\b)", RegexOption.IGNORE_CASE)
    val escapedContextTagPrefix = Regex("&lt;(\\s*/?\\s*(?:persona|jarvis)-context\\b)", RegexOption.IGNORE_CASE)
    private const val names = "(?:persona|jarvis)-(?:context|file)"
    val unclosedContextBlock = Regex("<$names\\b[^>]*>[\\s\\S]*$", RegexOption.IGNORE_CASE)
    val strayClosingTag = Regex("</\\s*$names\\s*>", RegexOption.IGNORE_CASE)
    /**
     * Strips internal block and single tags in one quote-aware linear pass, replacing each removed block or tag with
     * [replacement]. Worst-case O(n): failed opening-tag scans remember dead quote states, closing-tag lookups use a
     * lazy closing-tag index, and a per-name no-close watermark makes missing closing tags O(1) after the first miss.
     */
    fun stripInternalTags(text: String, replacement: String = " "): String =
        LinearTagScanner(text, replacement, ::isInternalBlockTagName, ::isInternalSingleTagName).strip()

    /** Strips only supervision blocks and tags in one quote-aware linear pass. */
    fun stripSupervisionTags(text: String, replacement: String = ""): String =
        LinearTagScanner(text, replacement, ::isSupervisionTagName, ::isSupervisionTagName).strip()
    val fileTag = Regex("\\s*<(?:persona|jarvis)-file\\b([^>]*?)/?>(?:\\s*</(?:persona|jarvis)-file>)?\\s*")
    private val contextToken = Regex("(?<!&lt;)<(?:persona|jarvis)-context(?:\\s+[^<>]*)?>|(?<!&lt;)</(?:persona|jarvis)-context\\s*>")

    data class ContextBlockSpan(
        val start: Int,
        val openEnd: Int,
        val closeAt: Int,
        val end: Int,
        val attributes: String,
        val body: String,
    )

    private class ContextTagToken(val start: Int, val end: Int, val isClose: Boolean, val attributes: String)

    /** Depth-aware linear O(n) scanner for top-level context blocks; recovers 2-opens-1-close historical blocks too. */
    fun findContextBlocks(text: String): List<ContextBlockSpan> {
        if (!text.contains("-context")) return emptyList()
        val tokens = ArrayList<ContextTagToken>()
        var hasClose = false
        for (match in contextToken.findAll(text)) {
            val tok = match.value
            val start = match.range.first
            val end = match.range.last + 1
            if (tok.startsWith("</")) {
                tokens += ContextTagToken(start, end, isClose = true, attributes = "")
                hasClose = true
                continue
            }
            if (tok.endsWith("/>")) continue
            var nameEnd = 1
            while (nameEnd < tok.length && !tok[nameEnd].isWhitespace() && tok[nameEnd] != '>') nameEnd++
            tokens += ContextTagToken(start, end, isClose = false, attributes = tok.substring(nameEnd, tok.length - 1))
        }
        if (!hasClose || tokens.size < 2) return emptyList()
        val count = tokens.size
        val bal = IntArray(count + 1)
        for (i in 0 until count) bal[i + 1] = bal[i] + if (tokens[i].isClose) -1 else 1
        val matchIdx = IntArray(count) { -1 }
        val nextAtBal = HashMap<Int, Int>(count)
        var minVal = count + 1
        var minIdx = -1
        for (i in count - 1 downTo 0) {
            if (tokens[i].isClose) {
                val v = bal[i + 1]
                nextAtBal[v] = i
                if (v <= minVal) {
                    minVal = v
                    minIdx = i
                }
                continue
            }
            matchIdx[i] = nextAtBal[bal[i]] ?: minIdx
        }
        val blocks = ArrayList<ContextBlockSpan>()
        var i = 0
        while (i < count) {
            if (tokens[i].isClose || matchIdx[i] < 0) {
                i++
                continue
            }
            val j = matchIdx[i]
            blocks += ContextBlockSpan(
                start = tokens[i].start,
                openEnd = tokens[i].end,
                closeAt = tokens[j].start,
                end = tokens[j].end,
                attributes = tokens[i].attributes,
                body = text.substring(tokens[i].end, tokens[j].start),
            )
            i = j + 1
        }
        return blocks
    }

    fun findLeadingContextBlocks(text: String): Pair<List<ContextBlockSpan>, Int> {
        val blocks = findContextBlocks(text)
        if (blocks.isEmpty()) return emptyList<ContextBlockSpan>() to 0
        var pos = 0
        var count = 0
        for (b in blocks) {
            if (text.substring(pos, b.start).isNotBlank()) break
            count++
            pos = b.end
        }
        return blocks.subList(0, count) to pos
    }

    fun stripLeadingContextBlocks(text: String): String {
        val (_, end) = findLeadingContextBlocks(text)
        return if (end > 0) text.substring(end) else text
    }

    fun stripContextBlocks(text: String, replacement: String = "", trimTrailingWhitespace: Boolean = true): String {
        val blocks = findContextBlocks(text)
        if (blocks.isEmpty()) return text
        val out = StringBuilder(text.length)
        var prev = 0
        for (b in blocks) {
            if (b.start < prev) continue
            out.append(text, prev, b.start)
            out.append(replacement)
            var end = b.end
            if (trimTrailingWhitespace) {
                while (end < text.length && text[end].isWhitespace()) end++
            }
            prev = end
        }
        out.append(text, prev, text.length)
        return out.toString()
    }

    fun hasContextTag(text: String) = text.contains("<persona-context") || text.contains("<jarvis-context")
    fun hasFileTag(text: String) = text.contains("<persona-file") || text.contains("<jarvis-file")
    fun isAppLink(text: String) = appSchemes.any { text.trim().startsWith("$it://") }
    fun canonicalAssistantPath(path: String?) = if (path == "j") "persona" else path
    fun canonicalTab(tab: String?) = if (tab.equals("jarvis", ignoreCase = true)) "persona" else tab
    private val builtinAliases = mapOf("jarvis" to "persona-visor", "jarvis-circuit" to "persona-circuit", "jarvis-pixel" to "persona-pixel", "jarvis-facet" to "persona-facet", "jarvis-blob" to "persona-blob")
    fun canonicalBuiltin(id: String?) = builtinAliases[id] ?: id
    fun builtinForHub(id: String, features: Collection<String> = emptyList()) = if (CAPABILITY in features) id else builtinAliases.entries.firstOrNull { it.value == id }?.key ?: id
    fun managedProvider(source: String?) = source in personaServers
    fun canonicalTool(name: String) = when (name) {
        "ask_jarvis" -> "ask_persona"
        "jarvis_settings" -> "persona_settings"
        else -> name
    }

    fun replyReceiptSeed(kind: String, clientId: String) = "jarvis:reply:$kind:$clientId"
    fun operationHeaders(id: String): Map<String, String> = mapOf("X-Persona-Op-Id" to id)
}

private const val TAG_NORMAL = 0
private const val TAG_DOUBLE = 1
private const val TAG_SINGLE = 2
private const val TAG_CLOSE = 0
private const val TAG_SELF_CLOSING = 1
private const val TAG_OPEN_BLOCK = 2
private const val TAG_OPEN_SINGLE = 3

private data class ParsedTag(val kind: Int, val name: String, val end: Int)

private fun isTagNameChar(c: Char): Boolean = c in 'a'..'z' || c in 'A'..'Z' || c == '-'

private fun isRegexSpace(c: Char): Boolean =
    c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\u000B' || c == '\u000C'

private fun isWordChar(c: Char?): Boolean = c != null && (c.isLetterOrDigit() || c == '_')

private fun hasWordBoundary(name: String, next: Char?): Boolean =
    name.isNotEmpty() && isWordChar(name.last()) != isWordChar(next)

private fun isFixedInternalTagName(lower: String): Boolean =
    lower == "system-reminder" || lower == "command-name" || lower == "command-message" || lower == "command-args"

private fun isPrefixedTagName(lower: String, prefix: String): Boolean {
    if (!lower.startsWith(prefix) || lower.length == prefix.length) return false
    for (i in prefix.length until lower.length) {
        val c = lower[i]
        if (c !in 'a'..'z' && c != '-') return false
    }
    return true
}

private fun isSupervisionTagName(lower: String): Boolean =
    lower == "persona-supervision" || lower == "persona-supervision-round"

private fun isInternalBlockTagName(lower: String): Boolean =
    isFixedInternalTagName(lower) || isPrefixedTagName(lower, "local-command-") || isSupervisionTagName(lower)

private fun isInternalSingleTagName(lower: String): Boolean =
    isFixedInternalTagName(lower) || isPrefixedTagName(lower, "local-command-") ||
        isPrefixedTagName(lower, "persona-") || isPrefixedTagName(lower, "jarvis-")

/**
 * Single-pass, worst-case O(n) quote-aware tag/block stripper. Opening-tag scans use three quote states and memoize
 * failed states per (position, state) so repeated unclosed quotes cannot rescan the suffix. A non-self-closing block
 * open pairs only with a matching `</tagName\s*>` found through a lazy closing-tag index; once a tag name has no
 * closing tag after a position, a per-name watermark makes later same-name misses O(1). A self-closing `/>` tag is
 * always stripped alone and never paired with a later closing tag.
 */
private class LinearTagScanner(
    private val text: String,
    private val replacement: String,
    private val blockName: (String) -> Boolean,
    private val singleName: (String) -> Boolean,
) {
    private val length = text.length
    private var deadStates: ByteArray? = null
    private var path = IntArray(64)
    private var closeIndex: Map<String, ClosingTags>? = null
    private val closeCursor = HashMap<String, Int>()
    private val noCloseAfter = HashMap<String, Int>()

    private class ClosingTags(val starts: IntArray, val ends: IntArray)

    fun strip(): String {
        if (length == 0) return text
        val out = StringBuilder(length)
        var changed = false
        var i = 0
        while (i < length) {
            val c = text[i]
            if (c != '<') {
                out.append(c)
                i++
                continue
            }
            val tag = parseTagAt(i)
            if (tag == null) {
                out.append(c)
                i++
                continue
            }
            changed = true
            out.append(replacement)
            i = when (tag.kind) {
                TAG_CLOSE, TAG_SELF_CLOSING, TAG_OPEN_SINGLE -> tag.end
                else -> findClosingTag(tag.name, tag.end, i) ?: tag.end
            }
        }
        return if (changed) out.toString() else text
    }

    private fun parseTagAt(start: Int): ParsedTag? {
        if (start + 1 < length && text[start + 1] == '/') return parseClosingTagAt(start)
        var p = start + 1
        val nameStart = p
        while (p < length && isTagNameChar(text[p])) p++
        if (p == nameStart) return null
        val name = text.substring(nameStart, p).lowercase(Locale.ROOT)
        if (!blockName(name) && !singleName(name)) return null
        if (!hasWordBoundary(name, if (p < length) text[p] else null)) return null
        val gt = findOpenTagEnd(p)
        if (gt < 0) return null
        val selfClosing = gt > p && text[gt - 1] == '/'
        val kind = when {
            selfClosing -> TAG_SELF_CLOSING
            blockName(name) -> TAG_OPEN_BLOCK
            else -> TAG_OPEN_SINGLE
        }
        return ParsedTag(kind, name, gt + 1)
    }

    private fun parseClosingTagAt(start: Int): ParsedTag? {
        if (start + 2 > length || text[start] != '<' || text[start + 1] != '/') return null
        var p = start + 2
        val nameStart = p
        while (p < length && isTagNameChar(text[p])) p++
        if (p == nameStart) return null
        val name = text.substring(nameStart, p).lowercase(Locale.ROOT)
        if (!blockName(name) && !singleName(name)) return null
        var q = p
        while (q < length && isRegexSpace(text[q])) q++
        if (q < length && text[q] == '>') return ParsedTag(TAG_CLOSE, name, q + 1)
        return null
    }

    private fun findOpenTagEnd(start: Int): Int {
        var state = TAG_NORMAL
        var i = start
        var pathLen = 0
        while (i < length) {
            val dead = deadStates
            if (dead != null && (dead[i].toInt() and (1 shl state)) != 0) {
                markDead(pathLen)
                return -1
            }
            if (pathLen == path.size) path = path.copyOf(path.size * 2)
            path[pathLen++] = (i shl 2) or state
            val c = text[i]
            when (state) {
                TAG_NORMAL -> when (c) {
                    '"' -> state = TAG_DOUBLE
                    '\'' -> state = TAG_SINGLE
                    '>' -> return i
                }
                TAG_DOUBLE -> if (c == '"') state = TAG_NORMAL
                else -> if (c == '\'') state = TAG_NORMAL
            }
            i++
        }
        markDead(pathLen)
        return -1
    }

    private fun markDead(pathLen: Int) {
        var dead = deadStates
        if (dead == null) {
            dead = ByteArray(length)
            deadStates = dead
        }
        for (k in 0 until pathLen) {
            val code = path[k]
            val pos = code ushr 2
            val state = code and 3
            dead[pos] = (dead[pos].toInt() or (1 shl state)).toByte()
        }
    }

    private fun findClosingTag(name: String, openEnd: Int, openStart: Int): Int? {
        val cached = noCloseAfter[name]
        if (cached != null && openStart >= cached) return null
        val tags = closeIndex().get(name)
        if (tags == null) {
            noCloseAfter[name] = minOf(cached ?: Int.MAX_VALUE, openEnd)
            return null
        }
        var cursor = closeCursor[name] ?: 0
        val starts = tags.starts
        while (cursor < starts.size && starts[cursor] < openEnd) cursor++
        if (cursor >= starts.size) {
            closeCursor[name] = cursor
            noCloseAfter[name] = minOf(cached ?: Int.MAX_VALUE, openEnd)
            return null
        }
        closeCursor[name] = cursor + 1
        return tags.ends[cursor]
    }

    private fun closeIndex(): Map<String, ClosingTags> {
        closeIndex?.let { return it }
        val starts = HashMap<String, MutableList<Int>>()
        val ends = HashMap<String, MutableList<Int>>()
        var p = 0
        while (p + 1 < length) {
            val idx = text.indexOf("</", p)
            if (idx < 0) break
            val parsed = parseClosingTagAt(idx)
            if (parsed != null && blockName(parsed.name)) {
                starts.getOrPut(parsed.name) { ArrayList() }.add(idx)
                ends.getOrPut(parsed.name) { ArrayList() }.add(parsed.end)
                p = parsed.end
            } else {
                p = idx + 2
            }
        }
        val map = HashMap<String, ClosingTags>(starts.size)
        for ((name, list) in starts) {
            val endList = ends.getValue(name)
            map[name] = ClosingTags(list.toIntArray(), endList.toIntArray())
        }
        closeIndex = map
        return map
    }
}
