package persona.feature.settings

import android.content.Context
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.designsystem.LocalNativeTemplateStore
import persona.core.designsystem.NativeTemplateRequests
import persona.core.designsystem.NativeTemplateStore
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class NativeTemplatesScreenTest {
    @get:Rule
    val rule = createAndroidComposeRule<ComponentActivity>()

    private val consoleJson =
        """{"persona_template":1,"id":"example-console","name":"Agent console","browser":{"phone_nav":"tabs","main_chat":"plain","agents_view":"active","settings_view":"short"},"navigation":{"pages":[]}}"""

    @Test
    fun previewDoesNotApplyUntilExplicitTapAndDefaultRestores() {
        val prefs = rule.activity.getSharedPreferences("templates-ui-test", Context.MODE_PRIVATE)
        prefs.edit().clear().commit()
        val store = NativeTemplateStore(prefs)
        NativeTemplateRequests.clear()

        rule.setContent {
            PersonaTheme {
                CompositionLocalProvider(LocalNativeTemplateStore provides store) {
                    NativeTemplatesScreen(onBack = {})
                }
            }
        }

        rule.onNodeWithTag("template-preview").assertIsNotEnabled()
        rule.onNode(hasSetTextAction()).performTextInput(consoleJson)
        rule.onNodeWithTag("template-preview").assertIsEnabled().performClick()

        // Preview shows change + unsupported item and has NOT applied yet.
        assertFalse(store.enabled)
        rule.onNodeWithTag("template-plan-console").assertIsDisplayed()
        rule.onNodeWithTag("template-plan-navigation-part").assertIsDisplayed()

        // Apply enables the opt-in native Agent console locally.
        rule.onNodeWithTag("template-apply").assertIsEnabled().performClick()
        assertTrue(store.enabled)

        // Tap Done to return, then open built-in Default and restore.
        rule.onNodeWithTag("template-apply").performClick()
        rule.onNodeWithTag("template-default").assertIsDisplayed().performClick()
        rule.onNodeWithTag("template-apply").assertIsEnabled().performClick()
        assertFalse(store.enabled)
    }

    @Test
    fun deepLinkPendingPayloadOpensPreviewWithoutApplying() {
        val prefs = rule.activity.getSharedPreferences("templates-deeplink-test", Context.MODE_PRIVATE)
        prefs.edit().clear().commit()
        val store = NativeTemplateStore(prefs)
        NativeTemplateRequests.offer(consoleJson)

        rule.setContent {
            PersonaTheme {
                CompositionLocalProvider(LocalNativeTemplateStore provides store) {
                    NativeTemplatesScreen(onBack = {})
                }
            }
        }

        rule.onNodeWithTag("template-plan-console").assertIsDisplayed()
        assertFalse(store.enabled)
    }
}
