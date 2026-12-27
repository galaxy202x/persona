package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.dp
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.SwarmSummary
import persona.spacepro.ui.SpatialInterface
import persona.spacepro.ui.SpatialTokens
import persona.spacepro.ui.expandedThreadHeaderLimit
import persona.spacepro.ui.SpatialSwarmBoardTriggerRow

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w460dp-h580dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProHeaderUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule val rule = createComposeRule()

    @Test fun aShortDetachedPaneKeepsTheEditorReachableWhenTheBoardOpens() {
        assertEquals(SpatialTokens.HitMin, expandedThreadHeaderLimit(300.dp))
        assertEquals(112.dp, expandedThreadHeaderLimit(400.dp))
        assertEquals(288.dp, expandedThreadHeaderLimit(600.dp))
    }

    @Test fun aWeightedProgressControlCanBeMeasuredAndActivatedAtLargeType() {
        val summary = SwarmSummary(present = true, title = "Trip plan", active = true, workerCount = 3, workingCount = 1)
        var narrow by mutableStateOf(true)
        var opened = 0
        rule.setContent {
            CompositionLocalProvider(LocalDensity provides Density(LocalDensity.current.density, 2f)) {
                SpatialInterface {
                    FlowRow(Modifier.fillMaxWidth()) {
                        Box(Modifier.size(100.dp, 60.dp))
                        Box(Modifier.weight(1f)) {
                            SpatialSwarmBoardTriggerRow(summary, narrow) { opened++ }
                        }
                    }
                }
            }
        }
        val trigger = rule.onNodeWithText("Trip plan")
        trigger.assertIsDisplayed().performClick()
        rule.runOnIdle { narrow = false }
        trigger.assertIsDisplayed().performClick()
        assertEquals(2, opened)
    }
}
