package persona.feature.settings

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.mutableStateOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantPermissionDefaults
import persona.core.contracts.api.HubLauncher
import persona.core.contracts.api.ModelBinding
import persona.core.contracts.api.ModelCatalog
import persona.core.contracts.api.ModelConfiguration
import persona.core.contracts.api.ModelConfigurationDraft
import persona.core.contracts.api.ModelProfileTier
import persona.core.contracts.api.ModelPurpose
import persona.core.contracts.api.ModelPurposeDetail
import persona.core.contracts.api.ModelPurposeSave
import persona.core.contracts.api.ModelRole
import persona.core.contracts.api.ModelRoleSave
import persona.core.contracts.api.ModelRoleSaveInput
import persona.core.contracts.api.ModelRolesView
import persona.core.contracts.api.PermissionTier
import persona.core.contracts.api.ProviderModels
import persona.core.contracts.api.ProviderSetup
import persona.core.contracts.api.ResolvedPermission
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h1200dp-xhdpi")
class AgentPermissionsSettingsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun modelSavesDefaultSupervisionAndResetsRolePermission() = runBlocking {
        var savedMode: String? = null
        var savedUpdate: AssistantConfigUpdate? = null
        var savedRoleMode: String? = "keep"
        val purpose = ModelPurpose(
            id = "agent.new",
            name = "New Agent",
            kind = "launcher",
            fields = listOf("permission_mode"),
            effective = ModelBinding(permissionMode = "auto"),
            effectivePermission = ResolvedPermission(mode = "auto", sourceKind = "global_default", sourceLabel = "Default"),
        )
        val models = object : ModelConfiguration {
            override suspend fun catalog() = ModelCatalog(purposes = listOf(purpose))
            override suspend fun purpose(id: String) = ModelPurposeDetail(purpose)
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft): ModelPurposeSave {
                savedMode = draft.permissionMode
                return ModelPurposeSave.Saved(ModelPurposeDetail(purpose.copy(effective = ModelBinding(permissionMode = draft.permissionMode))))
            }
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
        }
        val assistant = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: persona.core.contracts.SessionKey) = Unit
            override suspend fun tasks(): List<persona.core.contracts.api.ScheduledTask> = emptyList()
            override suspend fun saveTask(task: persona.core.contracts.api.ScheduledTask) = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): persona.core.contracts.SessionKey = error("unused")
            override suspend fun freshTask(id: String): persona.core.contracts.api.ScheduledTask = error("unused")
            override suspend fun runs(): List<persona.core.contracts.api.Run> = emptyList()
            override suspend fun notes(): persona.core.contracts.api.AssistantNotes = error("unused")
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<persona.core.contracts.api.MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun config() = AssistantConfig(
                agentCardSupervision = "main_only",
                permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
            )
            override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
                savedUpdate = update
                return AssistantConfig(
                    agentCardSupervision = update.agentCardSupervision ?: "main_only",
                    defaultPermissionMode = update.defaultPermissionMode,
                    permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
                )
            }
            override suspend fun modelRoles() = ModelRolesView(
                revision = 3,
                roles = linkedMapOf(
                    "builder" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Builder", permissionMode = "default")),
                ),
            )
            override suspend fun saveModelRole(id: String, input: ModelRoleSaveInput): ModelRoleSave {
                savedRoleMode = input.tier.permissionMode
                return ModelRoleSave.Saved(ModelRolesView(revision = 4, roles = linkedMapOf(id to ModelRole(input.tier))))
            }
            override suspend fun memoryCards() = error("unused")
            override suspend fun deleteMemory(name: String) = error("unused")
        }
        val model = AgentPermissionsModel(models, assistant)
        model.load()
        assertTrue(model.state.value.personaPermissionUnset)
        model.saveAgentDefaultMode("default")
        assertEquals("default", savedMode)
        model.saveSupervisionScope("off")
        assertEquals("off", savedUpdate?.agentCardSupervision)
        model.saveRolePermission("builder", null)
        assertEquals(null, savedRoleMode)
    }

    @Test fun rendersUnifiedPermissionsSectionsAndAutoExpandsUnsetPersonaPermission() {
        val state = AgentPermissionsUiState(
            agentDefaultPurpose = ModelPurpose(
                id = "agent.new",
                name = "New Agent",
                kind = "launcher",
                fields = listOf("permission_mode"),
                effective = ModelBinding(permissionMode = "auto"),
                effectivePermission = ResolvedPermission(mode = "auto", sourceKind = "global_default", sourceLabel = "Default"),
            ),
            config = AssistantConfig(
                agentCardSupervision = "main_only",
                permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
            ),
            rolesView = ModelRolesView(
                revision = 1,
                roles = linkedMapOf(
                    "builder" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Builder")),
                    "writer" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Writer", permissionMode = "default")),
                ),
            ),
        )
        val dark = mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark.value, reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background).testTag("perm-settings-shot")) {
                    LazyColumn(Modifier.fillMaxSize()) {
                        agentPermissionsSections(
                            state = state,
                            personaExpanded = false,
                            onTogglePersonaExpanded = {},
                            onPickAgentDefault = {},
                            onPickSupervision = {},
                            onPickRole = {},
                            onResetRole = {},
                            onPickPersonaDefault = {},
                        )
                    }
                }
            }
        }
        rule.onNodeWithText("Agent default permission").assertIsDisplayed()
        rule.onNodeWithText("Who handles requests for confirmation?").assertIsDisplayed()
        rule.onNodeWithText("Stricter than the default").assertIsDisplayed()
        rule.onNodeWithTag("agent-perm-persona-warning").assertIsDisplayed()
        capture("perm-settings-shot", "android-permissions-settings-light")
        rule.runOnIdle { dark.value = true }
        capture("perm-settings-shot", "android-permissions-settings-dark")
    }

    @Test fun unifiedTierModelSavesSparseTierVerifiesEchoAndRequiresConfirmationForFullAccess() = runBlocking {
        var currentTier: PermissionTier = PermissionTier.Default
        var explicit = false
        val writes = mutableListOf<AssistantConfigUpdate>()
        val assistant = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: persona.core.contracts.SessionKey) = Unit
            override suspend fun tasks(): List<persona.core.contracts.api.ScheduledTask> = emptyList()
            override suspend fun saveTask(task: persona.core.contracts.api.ScheduledTask) = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): persona.core.contracts.SessionKey = error("unused")
            override suspend fun freshTask(id: String): persona.core.contracts.api.ScheduledTask = error("unused")
            override suspend fun runs(): List<persona.core.contracts.api.Run> = emptyList()
            override suspend fun notes(): persona.core.contracts.api.AssistantNotes = error("unused")
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<persona.core.contracts.api.MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun config() = AssistantConfig(
                manager = "assistant",
                permissionTier = currentTier,
                permissionTierExplicit = explicit,
                permissionTiers = PermissionTier.ALL,
                agentCardSupervision = "main_only",
            )
            override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
                writes += update
                update.permissionTier?.let {
                    currentTier = it
                    explicit = true
                }
                return config()
            }
            override suspend fun memoryCards() = error("unused")
            override suspend fun deleteMemory(name: String) = error("unused")
        }
        val model = AgentPermissionsModel(models = null, assistant = assistant)
        model.load()
        assertTrue(model.state.value.unifiedTierSupported)
        assertFalse(model.state.value.unifiedTierExplicit)
        assertEquals(PermissionTier.ALL, model.state.value.unifiedTiers)

        // Unpersisted default can be saved explicitly.
        model.saveUnifiedTier(PermissionTier.Default, confirmFullAccess = false)
        assertEquals(AssistantConfigUpdate(permissionTier = PermissionTier.Default), writes.last())
        assertTrue(model.state.value.unifiedTierExplicit)

        // Switching to acceptEdits sends only permission_tier.
        model.saveUnifiedTier(PermissionTier.AcceptEdits, confirmFullAccess = false)
        assertEquals(AssistantConfigUpdate(permissionTier = PermissionTier.AcceptEdits), writes.last())
        assertEquals(PermissionTier.AcceptEdits, model.state.value.unifiedTier)

        // Full access without confirmFullAccess is refused client-side without writing.
        val beforeFull = writes.size
        model.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = false)
        assertEquals(beforeFull, writes.size)

        // Full access with confirmFullAccess sends permission_tier + confirm_autonomous.
        model.saveUnifiedTier(PermissionTier.FullAccess, confirmFullAccess = true)
        assertEquals(
            AssistantConfigUpdate(permissionTier = PermissionTier.FullAccess, confirmAutonomous = true),
            writes.last(),
        )
        assertEquals(PermissionTier.FullAccess, model.state.value.unifiedTier)
    }

    @Test fun unifiedPermissionsUiConvergesFourTiersHidesLegacyControlsAndSupportsThreeTierCompat() {
        val selected = mutableListOf<PermissionTier>()
        val unpersistedState = AgentPermissionsUiState(
            agentDefaultPurpose = ModelPurpose(
                id = "agent.new",
                name = "New Agent",
                kind = "launcher",
                fields = listOf("permission_mode"),
                effective = ModelBinding(permissionMode = "default"),
            ),
            config = AssistantConfig(
                manager = "assistant",
                permissionTier = PermissionTier.Default,
                permissionTierExplicit = false,
                permissionTiers = PermissionTier.ALL,
                agentCardSupervision = "main_only",
                permissionDefaults = AssistantPermissionDefaults(version = 1, manager = "assistant", modes = AssistantPermissionDefaults.MODES),
            ),
            rolesView = ModelRolesView(
                revision = 1,
                roles = linkedMapOf(
                    "builder" to ModelRole(ModelProfileTier(launcher = "claude", displayName = "Builder", permissionMode = "auto")),
                ),
            ),
        )
        val shownState = mutableStateOf(unpersistedState)
        val confirmOpen = mutableStateOf(false)
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    LazyColumn(Modifier.fillMaxSize()) {
                        agentPermissionsSections(
                            state = shownState.value,
                            personaExpanded = false,
                            onTogglePersonaExpanded = {},
                            onPickAgentDefault = {},
                            onPickSupervision = {},
                            onPickRole = {},
                            onResetRole = {},
                            onPickPersonaDefault = {},
                            onSelectUnifiedTier = { tier ->
                                selected += tier
                                if (tier == PermissionTier.FullAccess) confirmOpen.value = true
                            },
                        )
                    }
                    if (confirmOpen.value) {
                        UnifiedFullAccessConfirmDialog(
                            busy = false,
                            onConfirm = { confirmOpen.value = false },
                            onDismiss = { confirmOpen.value = false },
                        )
                    }
                }
            }
        }
        // Single four-tier selector replaces legacy default / role / persona sections; routing stays visible.
        rule.onNodeWithTag("unified-permission-tier").assertIsDisplayed()
        rule.onNodeWithTag("unified-permission-tier-unpersisted").assertIsDisplayed()
        rule.onNodeWithTag("unified-permission-tier-default").assertIsDisplayed()
        rule.onNodeWithTag("unified-permission-tier-acceptEdits").assertIsDisplayed()
        rule.onNodeWithTag("unified-permission-tier-auto").assertIsDisplayed()
        rule.onNodeWithTag("unified-permission-tier-bypassPermissions").assertIsDisplayed()
        rule.onNodeWithTag("agent-perm-supervision").assertIsDisplayed()
        rule.onAllNodesWithTag("agent-perm-default").assertCountEquals(0)
        rule.onAllNodesWithTag("agent-perm-persona").assertCountEquals(0)
        rule.onAllNodesWithTag("agent-perm-role-builder").assertCountEquals(0)

        // Clicking pre-highlighted tier while unpersisted triggers save.
        rule.onNodeWithTag("unified-permission-tier-default").performClick()
        assertEquals(listOf(PermissionTier.Default), selected)

        // Selecting Full access opens confirmation dialog.
        rule.onNodeWithTag("unified-permission-tier-bypassPermissions").performClick()
        rule.onNodeWithTag("unified-full-access-confirm").assertIsDisplayed()
        rule.onNodeWithText("Enable Full access?").assertIsDisplayed()

        // Older 3-tier manager omitting permission_tiers and permission_tier_explicit hides acceptEdits.
        rule.runOnIdle {
            confirmOpen.value = false
            shownState.value = AgentPermissionsUiState(
                catalogPermissionTier = PermissionTier.Auto,
                config = AssistantConfig(
                    manager = "assistant",
                    permissionTier = PermissionTier.Auto,
                    agentCardSupervision = "main_only",
                ),
            )
        }
        rule.onNodeWithTag("unified-permission-tier-default").assertIsDisplayed()
        rule.onAllNodesWithTag("unified-permission-tier-acceptEdits").assertCountEquals(0)
        rule.onNodeWithTag("unified-permission-tier-auto").assertIsDisplayed()
        rule.onNodeWithTag("unified-permission-tier-bypassPermissions").assertIsDisplayed()
        rule.onAllNodesWithTag("unified-permission-tier-unpersisted").assertCountEquals(0)

        // Unrecognized future tier surfaces an explicit unknown notice instead of appearing as Default.
        rule.runOnIdle {
            shownState.value = AgentPermissionsUiState(
                config = AssistantConfig(
                    manager = "assistant",
                    permissionTier = PermissionTier.Unknown("future_tier"),
                    permissionTierExplicit = true,
                    permissionTiers = PermissionTier.ALL,
                ),
            )
        }
        rule.onNodeWithTag("unified-permission-tier-unknown").assertIsDisplayed()
    }

    @Test fun cursorProviderDetailFollowsAuthoritativeTierAndPreservesLegacyUnpersistedFallback() = runBlocking {
        val cursorLauncher = HubLauncher(
            name = "cursor",
            agent = "cursor",
            defaultPermissionMode = "acceptEdits",
        )
        val providerApi = object : ProviderSetup {
            var writes = 0
            override suspend fun presets() = emptyList<persona.core.contracts.api.ProviderPreset>()
            override suspend fun add(provider: persona.core.contracts.api.NewProvider) = Unit
            override suspend fun launchers(): List<HubLauncher> = listOf(cursorLauncher)
            override suspend fun launcher(name: String): HubLauncher = cursorLauncher
            override suspend fun setDefaultPermissionMode(name: String, mode: String): HubLauncher {
                writes += 1
                return cursorLauncher.copy(defaultPermissionMode = mode)
            }
            override suspend fun remove(name: String) = Unit
            override suspend fun restore(name: String) = Unit
            override suspend fun check(name: String, machine: String?) = error("unused")
            override suspend fun importPreview(machine: String, alias: String?) = error("unused")
            override suspend fun import(machine: String, names: List<String>, alias: String?) = error("unused")
        }
        fun fakeAssistant(config: AssistantConfig) = object : AssistantManagement {
            override suspend fun warm() = Unit
            override suspend fun endConversation(session: persona.core.contracts.SessionKey) = Unit
            override suspend fun tasks(): List<persona.core.contracts.api.ScheduledTask> = emptyList()
            override suspend fun saveTask(task: persona.core.contracts.api.ScheduledTask) = task
            override suspend fun deleteTask(id: String) = Unit
            override suspend fun runTask(id: String): persona.core.contracts.SessionKey = error("unused")
            override suspend fun freshTask(id: String): persona.core.contracts.api.ScheduledTask = error("unused")
            override suspend fun runs(): List<persona.core.contracts.api.Run> = emptyList()
            override suspend fun notes(): persona.core.contracts.api.AssistantNotes = error("unused")
            override suspend fun setNotes(text: String) = Unit
            override suspend fun memory(): List<persona.core.contracts.api.MemoryFile> = emptyList()
            override suspend fun saveMemory(name: String, content: String) = Unit
            override suspend fun config() = config
            override suspend fun memoryCards() = error("unused")
            override suspend fun deleteMemory(name: String) = error("unused")
        }
        fun fakeModels(catalogTier: PermissionTier?) = object : ModelConfiguration {
            override suspend fun catalog() = ModelCatalog(permissionTier = catalogTier)
            override suspend fun purpose(id: String) = error("unused")
            override suspend fun save(purpose: ModelPurpose, draft: ModelConfigurationDraft) = error("unused")
            override suspend fun providerModels(provider: String, refresh: Boolean, machine: String?): ProviderModels? = null
        }

        // 1. Persisted 4-tier manager: authoritative, blocks conflicting Cursor write.
        val persistedModel = ProviderDetailModel(
            api = providerApi,
            name = "cursor",
            assistant = fakeAssistant(AssistantConfig(permissionTier = PermissionTier.Auto, permissionTierExplicit = true)),
            models = fakeModels(PermissionTier.Auto),
        )
        persistedModel.load()
        assertEquals(PermissionTier.Auto, persistedModel.state.value.authoritativeUnifiedPermissionTier)
        assertFalse(persistedModel.setDefaultPermissionMode("default"))
        assertEquals(0, providerApi.writes)

        // 2. Unpersisted fresh 4-tier manager (permission_tier_explicit == false): stays legacy-writable.
        val unpersistedModel = ProviderDetailModel(
            api = providerApi,
            name = "cursor",
            assistant = fakeAssistant(AssistantConfig(permissionTier = PermissionTier.Default, permissionTierExplicit = false)),
            models = fakeModels(null),
        )
        unpersistedModel.load()
        assertEquals(null, unpersistedModel.state.value.authoritativeUnifiedPermissionTier)
        assertTrue(unpersistedModel.setDefaultPermissionMode("default"))
        assertEquals(1, providerApi.writes)

        // 3. Older 3-tier manager (omits permission_tier_explicit; /model-config projects persisted permission_tier): authoritative.
        val legacyThreeTierConfigured = ProviderDetailModel(
            api = providerApi,
            name = "cursor",
            assistant = fakeAssistant(AssistantConfig(permissionTier = PermissionTier.FullAccess)),
            models = fakeModels(PermissionTier.FullAccess),
        )
        legacyThreeTierConfigured.load()
        assertEquals(PermissionTier.FullAccess, legacyThreeTierConfigured.state.value.authoritativeUnifiedPermissionTier)
        assertFalse(legacyThreeTierConfigured.setDefaultPermissionMode("default"))
        assertEquals(1, providerApi.writes)

        // 4. Older 3-tier manager without persisted tier (/model-config omits permission_tier): stays legacy-writable.
        val legacyThreeTierUnconfigured = ProviderDetailModel(
            api = providerApi,
            name = "cursor",
            assistant = fakeAssistant(AssistantConfig(permissionTier = PermissionTier.Default)),
            models = fakeModels(null),
        )
        legacyThreeTierUnconfigured.load()
        assertEquals(null, legacyThreeTierUnconfigured.state.value.authoritativeUnifiedPermissionTier)
    }

    private fun capture(tag: String, filename: String) {
        val directory = File(System.getProperty("persona.shots") ?: "build/agent-permissions-shots").also { it.mkdirs() }
        val image = rule.onNodeWithTag(tag).captureToImage().asAndroidBitmap()
        File(directory, "$filename.png").outputStream().use { assertTrue(image.compress(Bitmap.CompressFormat.PNG, 100, it)) }
    }
}
