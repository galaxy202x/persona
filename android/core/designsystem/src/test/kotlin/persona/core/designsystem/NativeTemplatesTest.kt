package persona.core.designsystem

import android.content.Context
import android.content.SharedPreferences
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.util.Base64
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class NativeTemplatesTest {
    private val sharedLink =
        "https://hub.example/settings?tab=general&template=eyJwZXJzb25hX3RlbXBsYXRlIjoxLCJpZCI6ImV4YW1wbGUtY29uc29sZSIsIm5hbWUiOnsiZW4iOiJBZ2VudCBjb25zb2xlIiwiemgtSGFucyI6IkFnZW50IOaOp-WItuWPsCJ9LCJicm93c2VyIjp7InBob25lX25hdiI6InRhYnMiLCJtYWluX2NoYXQiOiJwbGFpbiIsImFnZW50c192aWV3IjoiYWN0aXZlIiwic2V0dGluZ3NfdmlldyI6InNob3J0Iiwic2lkZWJhcl92aWV3IjoiYWdlbnRzIn19"

    private lateinit var prefs: SharedPreferences

    @Before
    fun setUp() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        prefs = context.getSharedPreferences("native-templates-test", Context.MODE_PRIVATE)
        prefs.edit().clear().commit()
    }

    @Test
    fun sharedLinkParsesPlansAppliesPersistsAndRestoresDefault() {
        val template = PersonaTemplate.parse(sharedLink)
        assertEquals("example-console", template.id)
        assertEquals("Agent console", template.title("en"))
        assertEquals("Agent 控制台", template.title("zh-Hans"))
        assertEquals("tabs", template.browser?.phoneNav)
        assertEquals("plain", template.browser?.mainChat)
        assertEquals("active", template.browser?.agentsView)
        assertEquals("short", template.browser?.settingsView)
        assertEquals("agents", template.browser?.sidebarView)

        val store = NativeTemplateStore(prefs)
        assertFalse(store.enabled)
        val plan = store.plan(template)
        assertTrue(plan.any { it.id == "console" && it.status == NativeTemplateItem.Status.Change })
        assertTrue(plan.any { it.id == "chat" && it.status == NativeTemplateItem.Status.Change })
        assertTrue(plan.any { it.id == "agents" && it.status == NativeTemplateItem.Status.Change })
        assertTrue(plan.any { it.id == "settings" && it.status == NativeTemplateItem.Status.Change })

        assertTrue(store.apply(template, "en"))
        assertTrue(store.enabled)
        assertTrue(store.agentsConsole)
        assertTrue(store.plainMainChat)
        assertTrue(store.shortSettings)
        assertEquals("Agent console", store.templateName)

        // Already enabled -> console item reports Unchanged.
        val planAfterApply = store.plan(template)
        assertTrue(planAfterApply.any { it.id == "console" && it.status == NativeTemplateItem.Status.Unchanged })

        // Relaunch restores persisted device-local state.
        val relaunched = NativeTemplateStore(prefs)
        assertTrue(relaunched.enabled)
        assertEquals("Agent console", relaunched.templateName)

        // Default restores every native console choice.
        val defaultPlan = relaunched.plan(PersonaTemplate.Default)
        assertEquals(1, defaultPlan.size)
        assertEquals(NativeTemplateItem.Status.Change, defaultPlan.first().status)
        assertTrue(relaunched.apply(PersonaTemplate.Default))
        assertFalse(relaunched.enabled)
        assertEquals("", relaunched.templateName)

        // Default when already off -> Unchanged.
        val defaultAlreadyOff = relaunched.plan(PersonaTemplate.Default)
        assertEquals(NativeTemplateItem.Status.Unchanged, defaultAlreadyOff.first().status)
    }

    @Test
    fun parsesPlainJsonBase64UrlPersonaSchemeAndDefaultLiteral() {
        assertEquals(PersonaTemplate.Default, PersonaTemplate.parse("default"))
        val rawJson = """
            {
              "persona_template": 1,
              "id": "lean-1",
              "name": "Lean Console",
              "description": {"en": "Compact look", "ja": "コンパクト"},
              "browser": {
                "phone_nav": "tabs",
                "sidebar_icons": "monochrome",
                "modules_off": ["mail"],
                "main_chat": "plain",
                "agents_view": "active",
                "settings_view": "short",
                "sidebar_view": "agents"
              },
              "navigation": {"pages": []},
              "extensions": {"enable": []},
              "settings": {"autonomy": "guided"}
            }
        """.trimIndent()
        val fromJson = PersonaTemplate.parse(rawJson)
        assertEquals("lean-1", fromJson.id)
        assertEquals("Lean Console", fromJson.title("en"))
        assertEquals("Compact look", fromJson.detail("en"))
        assertEquals("コンパクト", fromJson.detail("ja"))
        assertTrue(fromJson.hasNavigation)
        assertTrue(fromJson.hasExtensions)
        assertTrue(fromJson.hasSettings)

        val b64 = Base64.getUrlEncoder().withoutPadding().encodeToString(rawJson.toByteArray(Charsets.UTF_8))
        assertEquals(fromJson, PersonaTemplate.parse(b64))
        assertEquals(fromJson, PersonaTemplate.parse("persona://template?template=$b64"))

        val store = NativeTemplateStore(prefs)
        val plan = store.plan(fromJson)
        assertTrue(plan.any { it.id == "navigation-part" && it.status == NativeTemplateItem.Status.Unsupported })
        assertTrue(plan.any { it.id == "extensions" && it.status == NativeTemplateItem.Status.Unsupported })
        assertTrue(plan.any { it.id == "server-settings" && it.status == NativeTemplateItem.Status.Unsupported })
    }

    @Test
    fun applyRejectsPartialBrowserLooks() {
        val partial = PersonaTemplate.parse(
            """{"persona_template":1,"id":"partial","name":"Partial","browser":{"main_chat":"plain","agents_view":"full","settings_view":"short"}}""",
        )
        val store = NativeTemplateStore(prefs)
        assertFalse(store.apply(partial))
        assertFalse(store.enabled)
    }

    @Test
    fun invalidTemplatesAreRefused() {
        val cases = listOf(
            "" to PersonaTemplate.ParseError.Empty,
            "{bad" to PersonaTemplate.ParseError.InvalidJson,
            "[]" to PersonaTemplate.ParseError.NotObject,
            "https://hub.example/settings" to PersonaTemplate.ParseError.NoTemplateParameter,
            "bm90IGEgdGVtcGxhdGU" to PersonaTemplate.ParseError.InvalidJson,
            "***not-base64***" to PersonaTemplate.ParseError.InvalidBase64,
            """{"persona_template":2,"id":"x","name":"X"}""" to PersonaTemplate.ParseError.Version,
            """{"persona_template":"1","id":"x","name":"X"}""" to PersonaTemplate.ParseError.Version,
            """{"persona_template":1,"id":"Bad_ID","name":"X"}""" to PersonaTemplate.ParseError.Id,
            """{"persona_template":1,"id":"x","name":""}""" to PersonaTemplate.ParseError.Name,
            """{"persona_template":1,"id":"x","name":{"fr":"Bonjour"}}""" to PersonaTemplate.ParseError.Name,
            """{"persona_template":1,"id":"x","name":"X","extra":1}""" to PersonaTemplate.ParseError.UnknownPart("extra"),
            """{"persona_template":1,"id":"x","name":"X","browser":{"unknown":"1"}}""" to PersonaTemplate.ParseError.UnknownPart("browser.unknown"),
            """{"persona_template":1,"id":"x","name":"X","browser":{"main_chat":"lean"}}""" to PersonaTemplate.ParseError.BrowserSetting("main_chat"),
            "a".repeat(PersonaTemplate.MAX_INPUT_BYTES + 1) to PersonaTemplate.ParseError.TooLarge,
        )
        for ((input, expected) in cases) {
            try {
                PersonaTemplate.parse(input)
                fail("Expected ParseException($expected) for input=${input.take(40)}")
            } catch (ex: PersonaTemplateParseException) {
                assertEquals("For input=${input.take(40)}", expected, ex.kind)
            }
        }
    }

    @Test
    fun deepLinksOnlyClaimTemplateParameters() {
        assertEquals(
            "eyJwZXJzb25hX3RlbXBsYXRlIjoxLCJpZCI6ImV4YW1wbGUtY29uc29sZSIsIm5hbWUiOnsiZW4iOiJBZ2VudCBjb25zb2xlIiwiemgtSGFucyI6IkFnZW50IOaOp-WItuWPsCJ9LCJicm93c2VyIjp7InBob25lX25hdiI6InRhYnMiLCJtYWluX2NoYXQiOiJwbGFpbiIsImFnZW50c192aWV3IjoiYWN0aXZlIiwic2V0dGluZ3NfdmlldyI6InNob3J0Iiwic2lkZWJhcl92aWV3IjoiYWdlbnRzIn19",
            NativeTemplateLink.parameter(sharedLink),
        )
        assertNull(NativeTemplateLink.parameter("https://hub.example/agents?template=abc"))
        assertEquals("default", NativeTemplateLink.parameter("persona://template?template=default"))
        assertEquals("default", NativeTemplateLink.parameter("persona://settings?template=default"))
        assertEquals("default", NativeTemplateLink.parameter("persona://settings/templates?template=default"))
        assertNull(NativeTemplateLink.parameter("https://hub.example/settings"))
        assertNull(NativeTemplateLink.parameter("persona://template"))
    }
}
