package persona.core.designsystem

import android.content.Context
import android.content.SharedPreferences
import androidx.compose.runtime.staticCompositionLocalOf
import java.net.URI
import java.net.URLDecoder
import java.util.Base64
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import persona.core.contracts.JsonCodec

/**
 * The shared Persona template format on Android (#40371, aligned with iOS #17129). Device looks stay on this device;
 * this native reader accepts the complete format and previews hub/navigation/extension/assistant-settings parts as
 * unsupported rather than claiming it changed them.
 */
data class PersonaTemplate(
    val id: String,
    val name: Map<String, String>,
    val description: Map<String, String> = emptyMap(),
    val browser: Browser? = null,
    val hasNavigation: Boolean = false,
    val hasExtensions: Boolean = false,
    val hasSettings: Boolean = false,
    val isBuiltIn: Boolean = false,
) {
    data class Browser(
        val phoneNav: String? = null,
        val mainChat: String? = null,
        val agentsView: String? = null,
        val settingsView: String? = null,
        val sidebarView: String? = null,
    )

    val isDefault: Boolean get() = id == DEFAULT_ID

    fun localized(values: Map<String, String>, language: String = "en"): String {
        val lang = when {
            language.startsWith("zh", ignoreCase = true) -> "zh-Hans"
            language.startsWith("ja", ignoreCase = true) -> "ja"
            else -> "en"
        }
        return values[lang] ?: values["en"] ?: values.values.firstOrNull().orEmpty()
    }

    fun title(language: String = "en", defaultTitle: String = "Default"): String =
        if (isBuiltIn) defaultTitle else localized(name, language)

    fun detail(language: String = "en", defaultDetail: String = ""): String =
        if (isBuiltIn) defaultDetail else localized(description, language)

    sealed interface ParseError {
        data object Empty : ParseError
        data object InvalidJson : ParseError
        data object InvalidBase64 : ParseError
        data object NoTemplateParameter : ParseError
        data object NotObject : ParseError
        data object Version : ParseError
        data object Id : ParseError
        data object Name : ParseError
        data class UnknownPart(val part: String) : ParseError
        data class BrowserSetting(val part: String) : ParseError
        data object TooLarge : ParseError
    }

    companion object {
        const val DEFAULT_ID = "default"
        const val MAX_INPUT_BYTES = 200_000

        private val ID_REGEX = Regex("""^[a-z0-9][a-z0-9-]{0,63}$""")
        private val KNOWN_TOP_KEYS = setOf(
            "persona_template",
            "id",
            "name",
            "description",
            "browser",
            "navigation",
            "extensions",
            "settings",
        )
        private val KNOWN_BROWSER_KEYS = setOf(
            "phone_nav",
            "sidebar_icons",
            "modules_off",
            "main_chat",
            "agents_view",
            "settings_view",
            "sidebar_view",
        )
        private val ALLOWED_LOCALES = setOf("en", "zh-Hans", "ja")

        val Default = PersonaTemplate(
            id = DEFAULT_ID,
            name = emptyMap(),
            description = emptyMap(),
            browser = Browser(
                phoneNav = "switch",
                mainChat = "full",
                agentsView = "full",
                settingsView = "full",
                sidebarView = "full",
            ),
            isBuiltIn = true,
        )

        @Throws(PersonaTemplateParseException::class)
        fun parse(input: String): PersonaTemplate {
            val trimmed = input.trim()
            if (trimmed.isEmpty()) throw PersonaTemplateParseException(ParseError.Empty)
            if (trimmed.toByteArray(Charsets.UTF_8).size > MAX_INPUT_BYTES) {
                throw PersonaTemplateParseException(ParseError.TooLarge)
            }
            if (trimmed == DEFAULT_ID) return Default
            val obj: JsonObject = when {
                trimmed.startsWith("{") || trimmed.startsWith("[") -> decodeObject(trimmed)
                hasUriScheme(trimmed) -> {
                    val encoded = extractTemplateQueryParam(trimmed)
                        ?: throw PersonaTemplateParseException(ParseError.NoTemplateParameter)
                    return parse(encoded)
                }
                else -> {
                    val decoded = decodeBase64Url(trimmed)
                        ?: throw PersonaTemplateParseException(ParseError.InvalidBase64)
                    if (decoded.size > MAX_INPUT_BYTES) {
                        throw PersonaTemplateParseException(ParseError.TooLarge)
                    }
                    decodeObject(String(decoded, Charsets.UTF_8))
                }
            }
            return parseObject(obj)
        }

        private fun hasUriScheme(text: String): Boolean {
            val uri = try { URI(text) } catch (_: Exception) { return false }
            return !uri.scheme.isNullOrBlank()
        }

        private fun extractTemplateQueryParam(url: String): String? {
            val uri = try { URI(url) } catch (_: Exception) { return null }
            val rawQuery = uri.rawQuery ?: return null
            for (part in rawQuery.split('&')) {
                if (part.isEmpty()) continue
                val name = decodeQueryComponent(part.substringBefore('=')) ?: return null
                if (name == "template") {
                    return decodeQueryComponent(part.substringAfter('=', ""))
                }
            }
            return null
        }

        private fun decodeQueryComponent(raw: String): String? = try {
            URLDecoder.decode(raw.replace("+", "%2B"), "UTF-8")
        } catch (_: IllegalArgumentException) {
            null
        }

        private fun decodeBase64Url(text: String): ByteArray? {
            val standard = text.replace('-', '+').replace('_', '/')
            val padded = standard + "=".repeat((4 - standard.length % 4) % 4)
            return try {
                Base64.getDecoder().decode(padded)
            } catch (_: IllegalArgumentException) {
                null
            }
        }

        private fun decodeObject(jsonText: String): JsonObject {
            val element: JsonElement = try {
                JsonCodec.parseToJsonElement(jsonText)
            } catch (_: Exception) {
                throw PersonaTemplateParseException(ParseError.InvalidJson)
            }
            return element as? JsonObject ?: throw PersonaTemplateParseException(ParseError.NotObject)
        }

        private fun parseObject(raw: JsonObject): PersonaTemplate {
            val version = (raw["persona_template"] as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull
            if (version != 1) throw PersonaTemplateParseException(ParseError.Version)
            val id = (raw["id"] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
            if (id == null || !ID_REGEX.matches(id)) throw PersonaTemplateParseException(ParseError.Id)
            val name = parseLocalized(raw["name"])
            if (name.isNullOrEmpty()) throw PersonaTemplateParseException(ParseError.Name)
            val unknownTop = raw.keys.firstOrNull { it !in KNOWN_TOP_KEYS }
            if (unknownTop != null) throw PersonaTemplateParseException(ParseError.UnknownPart(unknownTop))
            val browser = raw["browser"]?.let { value ->
                val obj = value as? JsonObject
                    ?: throw PersonaTemplateParseException(ParseError.BrowserSetting("browser"))
                val unknownBrowser = obj.keys.firstOrNull { it !in KNOWN_BROWSER_KEYS }
                if (unknownBrowser != null) {
                    throw PersonaTemplateParseException(ParseError.UnknownPart("browser.$unknownBrowser"))
                }
                fun mode(key: String, allowed: Set<String>): String? {
                    val v = obj[key] ?: return null
                    val str = (v as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                    if (str == null || str !in allowed) {
                        throw PersonaTemplateParseException(ParseError.BrowserSetting(key))
                    }
                    return str
                }
                // sidebar_icons and modules_off are accepted by schema/template.schema.json; not applied natively.
                obj["sidebar_icons"]?.let { v ->
                    val str = (v as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                    if (str == null) throw PersonaTemplateParseException(ParseError.BrowserSetting("sidebar_icons"))
                }
                obj["modules_off"]?.let { v ->
                    val arr = v as? JsonArray
                        ?: throw PersonaTemplateParseException(ParseError.BrowserSetting("modules_off"))
                    if (arr.any { (it as? JsonPrimitive)?.isString != true }) {
                        throw PersonaTemplateParseException(ParseError.BrowserSetting("modules_off"))
                    }
                }
                Browser(
                    phoneNav = mode("phone_nav", setOf("switch", "tabs")),
                    mainChat = mode("main_chat", setOf("full", "plain")),
                    agentsView = mode("agents_view", setOf("full", "active")),
                    settingsView = mode("settings_view", setOf("full", "short")),
                    sidebarView = mode("sidebar_view", setOf("full", "agents")),
                )
            }
            val description = parseLocalized(raw["description"]) ?: emptyMap()
            return PersonaTemplate(
                id = id,
                name = name,
                description = description,
                browser = browser,
                hasNavigation = raw["navigation"] != null,
                hasExtensions = raw["extensions"] != null,
                hasSettings = raw["settings"] != null,
                isBuiltIn = false,
            )
        }

        private fun parseLocalized(raw: JsonElement?): Map<String, String>? {
            if (raw == null) return null
            if (raw is JsonPrimitive && raw.isString) {
                val text = raw.content
                if (text.trim().isEmpty()) throw PersonaTemplateParseException(ParseError.Name)
                return mapOf("en" to text, "zh-Hans" to text, "ja" to text)
            }
            val obj = raw as? JsonObject ?: throw PersonaTemplateParseException(ParseError.Name)
            val out = LinkedHashMap<String, String>()
            for ((key, value) in obj) {
                val text = (value as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull
                if (key !in ALLOWED_LOCALES || text == null || text.trim().isEmpty()) {
                    throw PersonaTemplateParseException(ParseError.Name)
                }
                out[key] = text
            }
            return out.takeIf { it.isNotEmpty() }
        }
    }
}

/** Top-level parse exception for [PersonaTemplate.parse] (kept top-level for R8 release shrinking). */
class PersonaTemplateParseException(val kind: PersonaTemplate.ParseError) : IllegalArgumentException(kind.toString())

/** One line of the native template preview. Unsupported items are explicit; Apply never reports them as changed. */
data class NativeTemplateItem(
    val id: String,
    val title: String,
    val before: String,
    val after: String,
    val status: Status,
    val note: String? = null,
) {
    enum class Status { Change, Unchanged, Unsupported }
}

/** Localized strings supplied to [NativeTemplateStore.plan] so pure unit tests need no Android Resources. */
data class NativeTemplatePlanCopy(
    val agentConsoleTitle: String = "Agent console",
    val onLabel: String = "On",
    val offLabel: String = "Off",
    val consoleNote: String = "Main chat, Agents and Settings. Running and external conversations are together in Agents.",
    val mainChatTitle: String = "Main Chat",
    val mainChatBefore: String = "Everything",
    val mainChatAfter: String = "Questions, replies and work needing you",
    val agentsTitle: String = "Agents",
    val agentsBefore: String = "Everything",
    val agentsAfter: String = "Running agents by computer",
    val settingsTitle: String = "Settings",
    val settingsBefore: String = "Every category",
    val settingsAfter: String = "Common categories and More settings",
    val hubNavigationTitle: String = "Hub navigation",
    val hubNavigationNote: String = "Android does not apply the hub sidebar arrangement. The three native tabs are applied instead.",
    val extensionsTitle: String = "Extensions",
    val extensionsNote: String = "Apply extension changes from web or Settings › Integrations & Extensions on this device.",
    val assistantSettingsTitle: String = "Assistant settings",
    val assistantSettingsNote: String = "Server settings are not changed by this device preview.",
)

/** Snapshot of device-local native Agent console template state. */
data class NativeTemplateState(
    val enabled: Boolean = false,
    val templateName: String = "",
) {
    val agentsConsole: Boolean get() = enabled
    val plainMainChat: Boolean get() = enabled
    val shortSettings: Boolean get() = enabled
}

/**
 * Device-local persistence for opt-in native Agent console templates (#40371).
 * Stored in local SharedPreferences; never synced to a hub or other devices, and off by default.
 */
class NativeTemplateStore(private val preferences: SharedPreferences) {
    constructor(context: Context) : this(
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE),
    )

    private val current = MutableStateFlow(
        NativeTemplateState(
            enabled = readEnabled(),
            templateName = readName(),
        ),
    )

    val state: StateFlow<NativeTemplateState> = current.asStateFlow()
    val enabled: Boolean get() = current.value.enabled
    val templateName: String get() = current.value.templateName
    val agentsConsole: Boolean get() = current.value.agentsConsole
    val plainMainChat: Boolean get() = current.value.plainMainChat
    val shortSettings: Boolean get() = current.value.shortSettings

    fun plan(template: PersonaTemplate, copy: NativeTemplatePlanCopy = NativeTemplatePlanCopy()): List<NativeTemplateItem> {
        val isEnabled = enabled
        if (template.isDefault) {
            return listOf(
                item(
                    id = "navigation",
                    title = copy.agentConsoleTitle,
                    before = if (isEnabled) copy.onLabel else copy.offLabel,
                    after = copy.offLabel,
                    unchanged = !isEnabled,
                ),
            )
        }
        val b = template.browser
        val out = ArrayList<NativeTemplateItem>()
        if (b?.phoneNav != null || b?.mainChat != null || b?.agentsView != null || b?.settingsView != null || b?.sidebarView != null) {
            out += item(
                id = "console",
                title = copy.agentConsoleTitle,
                before = if (isEnabled) copy.onLabel else copy.offLabel,
                after = copy.onLabel,
                unchanged = isEnabled,
                note = copy.consoleNote,
            )
        }
        if (b?.mainChat == "plain") {
            out += item("chat", copy.mainChatTitle, copy.mainChatBefore, copy.mainChatAfter, unchanged = false)
        }
        if (b?.agentsView == "active") {
            out += item("agents", copy.agentsTitle, copy.agentsBefore, copy.agentsAfter, unchanged = false)
        }
        if (b?.settingsView == "short") {
            out += item("settings", copy.settingsTitle, copy.settingsBefore, copy.settingsAfter, unchanged = false)
        }
        if (template.hasNavigation) {
            out += NativeTemplateItem(
                id = "navigation-part",
                title = copy.hubNavigationTitle,
                before = "",
                after = "",
                status = NativeTemplateItem.Status.Unsupported,
                note = copy.hubNavigationNote,
            )
        }
        if (template.hasExtensions) {
            out += NativeTemplateItem(
                id = "extensions",
                title = copy.extensionsTitle,
                before = "",
                after = "",
                status = NativeTemplateItem.Status.Unsupported,
                note = copy.extensionsNote,
            )
        }
        if (template.hasSettings) {
            out += NativeTemplateItem(
                id = "server-settings",
                title = copy.assistantSettingsTitle,
                before = "",
                after = "",
                status = NativeTemplateItem.Status.Unsupported,
                note = copy.assistantSettingsNote,
            )
        }
        return out
    }

    fun apply(template: PersonaTemplate, language: String = "en"): Boolean {
        if (template.isDefault) {
            write(enabled = false, templateName = "")
            return true
        }
        val b = template.browser
        if (b?.mainChat != "plain" || b.agentsView != "active" || b.settingsView != "short") {
            return false
        }
        write(enabled = true, templateName = template.title(language))
        return true
    }

    private fun write(enabled: Boolean, templateName: String) {
        preferences.edit().apply {
            if (enabled) {
                putBoolean(KEY_ENABLED, true)
                putString(KEY_NAME, templateName)
            } else {
                remove(KEY_ENABLED)
                remove(KEY_NAME)
            }
        }.apply()
        current.value = NativeTemplateState(enabled = enabled, templateName = templateName)
    }

    private fun readEnabled(): Boolean = try {
        preferences.getBoolean(KEY_ENABLED, false)
    } catch (_: ClassCastException) {
        false
    }

    private fun readName(): String = try {
        preferences.getString(KEY_NAME, null).orEmpty()
    } catch (_: ClassCastException) {
        ""
    }

    private fun item(
        id: String,
        title: String,
        before: String,
        after: String,
        unchanged: Boolean,
        note: String? = null,
    ) = NativeTemplateItem(
        id = id,
        title = title,
        before = before,
        after = after,
        status = if (unchanged) NativeTemplateItem.Status.Unchanged else NativeTemplateItem.Status.Change,
        note = note,
    )

    companion object {
        const val PREFS_NAME = "persona-native-templates"
        const val KEY_ENABLED = "persona.android.console.enabled"
        const val KEY_NAME = "persona.android.console.name"
    }
}

/** Extracts the `template` query parameter from shared Settings or `persona://template` URLs. */
object NativeTemplateLink {
    fun parameter(url: String): String? {
        val trimmed = url.trim()
        if (trimmed.isEmpty()) return null
        val uri = try { URI(trimmed) } catch (_: Exception) { return null }
        val scheme = uri.scheme?.lowercase() ?: return null
        val rawQuery = uri.rawQuery ?: return null
        var value: String? = null
        for (part in rawQuery.split('&')) {
            if (part.isEmpty()) continue
            val name = try {
                URLDecoder.decode(part.substringBefore('=').replace("+", "%2B"), "UTF-8")
            } catch (_: IllegalArgumentException) {
                return null
            }
            if (name == "template") {
                value = try {
                    URLDecoder.decode(part.substringAfter('=', "").replace("+", "%2B"), "UTF-8")
                } catch (_: IllegalArgumentException) {
                    return null
                }
                break
            }
        }
        val found = value?.takeIf { it.isNotEmpty() } ?: return null
        if (scheme == "persona") {
            val host = uri.host?.lowercase()
            val path = uri.rawPath.orEmpty().trimEnd('/')
            return if (host == "template" || (host == "settings" && (path.isEmpty() || path == "/templates"))) found else null
        }
        if (scheme != "http" && scheme != "https") return null
        val path = uri.rawPath.orEmpty().trimEnd('/')
        return if (path.endsWith("/settings")) found else null
    }
}

/** Device-local native template store provided by the app composition root. */
val LocalNativeTemplateStore = staticCompositionLocalOf<NativeTemplateStore?> { null }

/** Whether the native Agent console three-tab mode is currently active on this device. */
val LocalAgentConsole = staticCompositionLocalOf { false }

/**
 * Pending template payload opened via deep link (`persona://template?template=...` or `.../settings?...&template=...`).
 * Held in memory until [NativeTemplatesScreen] loads it into the preview (never auto-applied).
 */
object NativeTemplateRequests {
    val pending = androidx.compose.runtime.mutableStateOf<String?>(null)
    val generation = androidx.compose.runtime.mutableLongStateOf(0L)

    fun offer(payload: String) {
        pending.value = payload
        generation.longValue += 1
    }

    fun take(): String? {
        val value = pending.value ?: return null
        pending.value = null
        return value
    }

    fun clear() {
        pending.value = null
    }
}
