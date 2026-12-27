package persona.feature.chat

import android.app.Application
import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Todo
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelRole
import persona.core.contracts.generated.CollaborationRoleSlug
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.RolePipelineHandler
import persona.core.contracts.generated.RolePipelineHandlerKind
import persona.core.contracts.generated.RolePipelineRecoveryKind
import persona.core.contracts.generated.RolePipelineSeatState
import persona.core.contracts.generated.RolePipelineStageID
import persona.core.contracts.generated.RolePipelineStageKind
import persona.core.contracts.generated.RolePipelineState
import persona.core.contracts.generated.RolePipelineSummary
import persona.core.contracts.generated.RolePipelineSummarySeat
import persona.core.contracts.generated.RolePipelineSummaryStage
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AssistantTrayEntry
import persona.core.designsystem.AssistantTrayTone
import persona.core.designsystem.JCard
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import java.io.File

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(application = Application::class, sdk = [35], qualifiers = "zh-rCN-w400dp-h800dp-xhdpi")
class MainPipelineDockShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun outDir(): File? =
        (System.getProperty("persona.shots") ?: System.getenv("PERSONA_DEMO_SHOTS_DIR"))
            ?.takeIf(String::isNotBlank)
            ?.let { File(it).apply { mkdirs() } }

    private fun sampleVerify() = RolePipelineSummary(
        state = RolePipelineState.Running,
        current = 2,
        total = 3,
        reworkRounds = 0,
        maxReworkRounds = 3,
        stages = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = true),
            RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), done = true),
            RolePipelineSummaryStage(
                RolePipelineStageID("s3"),
                RolePipelineStageKind.Verify,
                CollaborationRoleSlug("verifier"),
                current = true,
                verifySeats = listOf(
                    RolePipelineSummarySeat(CollaborationRoleSlug("sec"), RolePipelineSeatState.Passed),
                    RolePipelineSummarySeat(CollaborationRoleSlug("perf"), RolePipelineSeatState.Running),
                ),
            ),
        ),
        revision = 5,
        updatedAt = "2026-12-21T10:05:00Z",
        visibleInDock = true,
        attentionState = RolePipelineAttentionState.AutoProcessing,
        ownerActionRequired = false,
        handler = RolePipelineHandler(RolePipelineHandlerKind.StageAgent, CollaborationRoleSlug("verifier")),
        humanReason = "Stage 3 (@verifier) is checking the commit.",
        suggestedActions = emptyList(),
        technicalDetail = "state=running stage=3/3 effective=running",
    )

    private fun sampleRework() = RolePipelineSummary(
        state = RolePipelineState.Rework,
        effectiveState = RolePipelineEffectiveState.Rework,
        revision = 6,
        current = 1,
        total = 3,
        reworkRounds = 1,
        maxReworkRounds = 3,
        stages = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = true),
            RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), current = true, sentBack = true),
            RolePipelineSummaryStage(RolePipelineStageID("s3"), RolePipelineStageKind.Review, CollaborationRoleSlug("reviewer")),
        ),
        lastFinding = "重试退避在断网恢复时缺少随机抖动。",
        updatedAt = "2026-12-21T10:04:00Z",
        visibleInDock = true,
        attentionState = RolePipelineAttentionState.AutoProcessing,
        ownerActionRequired = false,
        handler = RolePipelineHandler(RolePipelineHandlerKind.StageAgent, CollaborationRoleSlug("coder")),
        humanReason = "Review sent changes back to the implementation stage.",
        suggestedActions = emptyList(),
        technicalDetail = "state=rework stage=2/3 effective=rework; last_rework=重试退避在断网恢复时缺少随机抖动。",
    )

    private fun sampleOwner() = RolePipelineSummary(
        state = RolePipelineState.NeedsUser,
        effectiveState = RolePipelineEffectiveState.Blocked,
        revision = 7,
        current = 1,
        total = 3,
        reworkRounds = 1,
        maxReworkRounds = 3,
        stages = listOf(
            RolePipelineSummaryStage(RolePipelineStageID("s1"), RolePipelineStageKind.Investigate, CollaborationRoleSlug("scout"), done = true),
            RolePipelineSummaryStage(RolePipelineStageID("s2"), RolePipelineStageKind.Implement, CollaborationRoleSlug("coder"), current = true),
            RolePipelineSummaryStage(RolePipelineStageID("s3"), RolePipelineStageKind.Review, CollaborationRoleSlug("reviewer")),
        ),
        updatedAt = "2026-12-21T10:03:00Z",
        visibleInDock = true,
        attentionState = RolePipelineAttentionState.OwnerActionRequired,
        ownerActionRequired = true,
        handler = RolePipelineHandler(RolePipelineHandlerKind.Owner),
        humanReason = "Stage 2 (@coder) is blocked and needs your decision.",
        suggestedActions = listOf(
            RolePipelineRecoveryKind.RetryStage,
            RolePipelineRecoveryKind.Unblock,
            RolePipelineRecoveryKind.SkipReview,
            RolePipelineRecoveryKind.HandoffSupervisor,
            RolePipelineRecoveryKind.Archive,
        ),
        technicalDetail = "state=needs_user stage=2/3 effective=blocked; last_receipt=blocked: /usr/local/bin/check",
    )

    private fun capture(tag: String, file: File) {
        val bitmap = rule.onNodeWithTag(tag).captureToImage().asAndroidBitmap()
        file.outputStream().use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    @Test fun renderDemoScreenshotsWhenRequested() {
        val dir = outDir() ?: return
        val singleTodo = Todo(id = "p1", title = "修复弱网登录闪退", origin = "main", rolePipeline = sampleVerify())
        val reworkTodo = Todo(id = "p2", title = "优化同步队列背压", origin = "main", rolePipeline = sampleRework())
        val singleItem = RolePipelineDockItem(singleTodo, singleTodo.rolePipeline!!)
        val reworkItem = RolePipelineDockItem(reworkTodo, reworkTodo.rolePipeline!!)
        val ownerTodo = Todo(id = "p3", title = "需要你决定才能继续", origin = "main", rolePipeline = sampleOwner())
        val ownerItem = RolePipelineDockItem(ownerTodo, ownerTodo.rolePipeline!!)
        val roles = CollaborationRoles(
            mapOf(
                "coder" to ModelRole(tier = ModelProfileTier(displayName = "代码实现")),
                "verifier" to ModelRole(tier = ModelProfileTier(displayName = "验证")),
                "architect" to ModelRole(tier = ModelProfileTier(displayName = "架构")),
            ),
        )

        var mode by mutableIntStateOf(0)
        rule.setContent {
            val dark = mode == 1 || mode == 3 || mode == 5
            PersonaTheme(darkTheme = dark, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalCollaborationRoles provides roles) {
                    val palette = PersonaTheme.palette
                    Box(
                        Modifier
                            .testTag("shot")
                            .width(390.dp)
                            .background(palette.background)
                            .padding(Tokens.Space.l),
                    ) {
                        when (mode) {
                            0 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.m)) {
                                JCard(Modifier.fillMaxWidth(), padding = Tokens.Space.m) {
                                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                                        Text("修复弱网登录闪退", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                        PipelineLaunchReceipt(singleItem.summary)
                                    }
                                }
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(singleItem), expanded = false, onToggle = {})
                                    AssistantTrayEntry("进行中", 2, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            1 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                MainPipelineDockCard(listOf(singleItem), selectedId = singleItem.todo.id, onSelect = {}, onOpenTask = {}, onSwapRole = { _, _ -> }, onCollapse = {})
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(singleItem), expanded = true, onToggle = {})
                                    AssistantTrayEntry("进行中", 2, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            2 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                MainPipelineDockCard(listOf(reworkItem, singleItem), selectedId = null, onSelect = {}, onOpenTask = {}, onSwapRole = { _, _ -> }, onCollapse = {})
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(reworkItem, singleItem), expanded = true, onToggle = {})
                                    AssistantTrayEntry("进行中", 3, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            4 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                MainPipelineDockCard(
                                    listOf(ownerItem, singleItem), selectedId = null, onSelect = {}, onOpenTask = {},
                                    onSwapRole = { _, _ -> }, onCollapse = {},
                                )
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(ownerItem, singleItem), expanded = true, onToggle = {})
                                    AssistantTrayEntry("进行中", 3, AssistantTrayTone.Progress, false, "收起", {})
                                }
                            }
                            5 -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                MainPipelineDockCard(
                                    listOf(ownerItem), selectedId = ownerItem.todo.id, onSelect = {}, onOpenTask = {},
                                    onSwapRole = { _, _ -> }, onCollapse = {},
                                )
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(ownerItem), expanded = false, onToggle = {})
                                }
                            }
                            else -> Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                JCard(Modifier.fillMaxWidth(), padding = Tokens.Space.m) {
                                    Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.s)) {
                                        Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                            Text("进行中 · 3 项", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            Text("2 条流水线", style = PersonaTheme.type.micro, color = palette.accent)
                                        }
                                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                            Text("更新接口错误码文档", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            Text("普通任务 · 进行中", style = PersonaTheme.type.caption, color = palette.ink2)
                                        }
                                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                            Text("修复弱网登录闪退", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            RolePipelineMiniRail(singleItem.summary)
                                        }
                                        Column(verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                                            Text("优化同步队列背压", style = PersonaTheme.type.bodyStrong, color = palette.ink)
                                            RolePipelineMiniRail(reworkItem.summary)
                                        }
                                    }
                                }
                                Row(horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s), verticalAlignment = Alignment.CenterVertically) {
                                    MainPipelineDockCapsule(listOf(reworkItem, singleItem), expanded = false, onToggle = {})
                                    AssistantTrayEntry("进行中", 3, AssistantTrayTone.Progress, true, "展开", {})
                                }
                            }
                        }
                    }
                }
            }
        }

        val names = listOf(
            "android-single-collapsed-light.png",
            "android-single-expanded-dark.png",
            "android-multi-rework-light.png",
            "android-mixed-progress-tray-dark.png",
            "android-owner-recovery-light.png",
            "android-owner-recovery-dark.png",
        )
        for ((index, name) in names.withIndex()) {
            rule.runOnIdle { mode = index }
            rule.waitForIdle()
            if (index == 5) {
                rule.onNodeWithTag("pipeline-technical-details").performClick()
                rule.waitForIdle()
            }
            capture("shot", File(dir, name))
        }
    }
}
