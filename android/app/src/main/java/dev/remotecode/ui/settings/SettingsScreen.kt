package dev.remotecode.ui.settings

import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.R

import dev.remotecode.i18n.appString
import dev.remotecode.i18n.LanguageSettingsItem
import androidx.compose.ui.res.stringResource

import android.content.Intent
import android.provider.Settings
import android.widget.Toast
import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import dev.remotecode.ui.common.ActionMenu
import dev.remotecode.ui.common.ActionMenuItem
import androidx.compose.material3.RadioButton
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.WrapText
import androidx.compose.material.icons.rounded.Build
import androidx.compose.material.icons.rounded.AccountTree
import androidx.compose.material.icons.rounded.Computer
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Terminal
import androidx.compose.material.icons.rounded.ViewSidebar
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.Lightbulb
import androidx.compose.material.icons.rounded.Notifications
import androidx.compose.material.icons.rounded.Palette
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.material.icons.rounded.NotificationsActive
import androidx.compose.material.icons.rounded.Public
import androidx.compose.material.icons.rounded.Sync
import androidx.compose.material.icons.rounded.NetworkCheck
import androidx.compose.material3.Icon
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationDrawerItem
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ChatScrollStyle
import dev.remotecode.data.ConnState
import dev.remotecode.data.ThinkingModes
import dev.remotecode.data.AppSwitchSetting
import dev.remotecode.notify.ConnectionService
import dev.remotecode.ui.chat.FooterDisplayDialog
import dev.remotecode.ui.common.AppUpdateItem
import dev.remotecode.ui.common.appVersion
import dev.remotecode.ui.common.SettingsSegment
import dev.remotecode.ui.common.rememberHaptics
import kotlinx.coroutines.launch

private data class SettingsLink(val title: String, val icon: ImageVector, val onClick: () -> Unit, val summary: String? = null)

private enum class SettingsCategory(@StringRes val label: Int?, val icon: ImageVector) {
    Connection(R.string.screen_settings_003, Icons.Rounded.Computer),
    Pc(null, Icons.Rounded.Terminal),
    Agents(R.string.screen_settings_013, Icons.Rounded.AccountTree),
    Notifications(R.string.screen_settings_019, Icons.Rounded.Notifications),
    Appearance(R.string.screen_settings_024, Icons.Rounded.Palette),
    Updates(R.string.screen_settings_030, Icons.Rounded.Sync);

    @Composable
    fun title() = label?.let { stringResource(it) } ?: "PC"
}

@Composable
fun SettingsScreen(onBack: () -> Unit, onChangeServer: () -> Unit, onAppearance: () -> Unit, onManage: (String) -> Unit, onNetLog: () -> Unit, onTerminals: () -> Unit = {}, onControlPaths: () -> Unit = {}) {
    val repo = RemoteCodeApp.instance.repository
    val store = repo.settingsStore
    val settings by repo.settings.collectAsState()
    val conn by repo.connection.collectAsState()
    val meta by repo.meta.collectAsState()
    val route by repo.route.collectAsState()
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val thinkingMenu = remember { mutableStateOf(false) }
    val chatScrollMenu = remember { mutableStateOf(false) }
    var showFooterDisplay by remember { mutableStateOf(false) }
    val s = settings ?: return
    val dependencyServer = remember(s.server, route, conn) { repo.api.server }
    val haptics = rememberHaptics()

    @Composable
    fun SettingSwitch(
        setting: AppSwitchSetting, icon: ImageVector, index: Int, count: Int,
        @StringRes summary: Int? = null, afterLaunch: (Boolean) -> Unit = {},
    ) {
        val checked = setting.checked(s)
        SettingsRow(
            stringResource(setting.label), icon, index, count, summary = summary?.let { stringResource(it) },
            trailing = { Switch(checked = checked, onCheckedChange = null) },
            onClick = settingsToggle(checked) { value -> scope.launch { store.setSwitch(setting, value) }; afterLaunch(value) },
        )
    }

    @Composable
    fun CategoryContent(category: SettingsCategory) {
        when (category) {
            SettingsCategory.Connection -> {
                val publicUrl = s.server?.publicUrl.orEmpty()
                // 保存済みの公開 URL があれば、古い一時 URL を隠す。
                val urls = s.server?.candidates.orEmpty().filterNot { url ->
                    url.contains("trycloudflare.com") && publicUrl.isNotBlank() && url != publicUrl.trimEnd('/')
                }
                val serverName = s.server?.name?.ifBlank { null } ?: meta?.host ?: appString(R.string.screen_settings_005)
                val urlSummary = if (urls.isEmpty()) appString(R.string.screen_settings_004)
                    else urls.joinToString("\n") { "${dev.remotecode.data.routeLabel(it)}: $it" }
                val connectionLinks = listOf(
                    SettingsLink(serverName, Icons.Rounded.Computer, onChangeServer, urlSummary),
                    SettingsLink(stringResource(R.string.screen_settings_006), Icons.Rounded.Sync, repo::reconnectNow),
                    SettingsLink(stringResource(R.string.screen_settings_008), Icons.Rounded.NetworkCheck, onNetLog, stringResource(R.string.screen_settings_007)),
                    SettingsLink(stringResource(R.string.screen_settings_010), Icons.Rounded.AccountTree, onControlPaths, stringResource(R.string.screen_settings_009)),
                )
                connectionLinks.forEachIndexed { index, (title, icon, open, summary) ->
                    SettingsRow(title, icon, index, connectionLinks.size, summary, onClick = open)
                }
            }
            SettingsCategory.Pc -> {
                SettingsRow(
                    stringResource(R.string.screen_settings_012), Icons.Rounded.Terminal, 0, 2,
                    summary = stringResource(R.string.screen_settings_011), onClick = onTerminals,
                )
                ServerDependenciesSection(api = repo.api, server = dependencyServer, connected = conn is ConnState.Connected, refreshAvailability = { expected, fresh -> repo.refreshMeta(expected, fresh) })
            }
            SettingsCategory.Agents -> {
                listOf(
                    Triple("claude", appString(R.string.screen_settings_014), appString(R.string.screen_settings_015)),
                    Triple("codex", appString(R.string.screen_settings_016), appString(R.string.screen_settings_017)),
                    Triple("antigravity", appString(R.string.screen_settings_018), appString(R.string.screen_settings_017)),
                ).forEachIndexed { i, (id, title, sub) ->
                    SettingsSegment(title, { dev.remotecode.ui.common.BrandIcon(id, 24.dp) }, i, 3, supporting = { Text(sub) }) {
                        onManage(id)
                    }
                }
            }
            SettingsCategory.Notifications -> {
                SettingSwitch(
                    AppSwitchSetting.BackgroundNotify, Icons.Rounded.NotificationsActive, 0, 2, summary = R.string.screen_settings_020,
                    afterLaunch = { on -> if (on) ConnectionService.start(context) else ConnectionService.stop(context) },
                )
                SettingsRow(
                    stringResource(R.string.screen_settings_023), Icons.Rounded.Notifications, 1, 2,
                    summary = stringResource(R.string.screen_settings_022),
                ) {
                    context.startActivity(
                        Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS).putExtra(Settings.EXTRA_APP_PACKAGE, context.packageName).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                    )
                }
            }
            SettingsCategory.Appearance -> {
                SettingsRow(
                    stringResource(R.string.screen_settings_026), Icons.Rounded.Palette, 0, 1,
                    summary = stringResource(R.string.screen_settings_025), prominent = true, onClick = onAppearance,
                )
                LanguageSettingsItem()
                RegionalCurrencySettingsItem(s.localCurrency, meta, store::setLocalCurrency)
                Spacer(Modifier.height(8.dp))
                Box {
                    SettingsRow(
                        stringResource(R.string.screen_settings_027), Icons.Rounded.Lightbulb, 0, 5,
                        summary = ThinkingModes.description(s.thinking),
                        trailing = { Text(ThinkingModes.label(s.thinking), color = MaterialTheme.colorScheme.primary) },
                    ) { thinkingMenu.value = true }
                    thinkingMenu.ActionMenu(
                        modifier = dev.remotecode.ui.common.hapticArea(),
                        offset = androidx.compose.ui.unit.DpOffset(56.dp, 0.dp),
                    ) {
                        ThinkingModes.all.forEach { m ->
                            thinkingMenu.ActionMenuItem(
                                ThinkingModes.label(m), summary = ThinkingModes.description(m),
                                leading = { RadioButton(selected = s.thinking == m, onClick = null) },
                            ) { haptics.tick(); scope.launch { store.setThinking(m) } }
                        }
                    }
                }
                SettingSwitch(AppSwitchSetting.ToolDetail, Icons.Rounded.Build, 1, 5, summary = R.string.screen_settings_028)
                SettingsRow(stringResource(R.string.chat_chat_screen_054), Icons.Rounded.Visibility, 2, 5) {
                    haptics.tick()
                    showFooterDisplay = true
                }
                Box {
                    SettingsRow(
                        stringResource(R.string.settings_chat_scroll_style), Icons.Rounded.ViewSidebar, 3, 5,
                        summary = stringResource(s.chatScrollStyle.label),
                        trailing = { Icon(Icons.Rounded.ExpandMore, null) },
                    ) { chatScrollMenu.value = true }
                    chatScrollMenu.ActionMenu(modifier = dev.remotecode.ui.common.hapticArea()) {
                        ChatScrollStyle.entries.forEach { style ->
                            chatScrollMenu.ActionMenuItem(
                                stringResource(style.label),
                                leading = { RadioButton(selected = s.chatScrollStyle == style, onClick = null) },
                            ) {
                                haptics.tick()
                                scope.launch { store.setChatScrollStyle(style) }
                            }
                        }
                    }
                }
                SettingSwitch(
                    AppSwitchSetting.BackgroundCommands, Icons.Rounded.Terminal, 4, 5,
                    summary = R.string.settings_background_commands_description,
                )

                Spacer(Modifier.height(8.dp))
                AppSwitchSetting.wraps.forEachIndexed { index, wrap ->
                    SettingSwitch(wrap, Icons.AutoMirrored.Rounded.WrapText, index, AppSwitchSetting.wraps.size)
                }
            }
            SettingsCategory.Updates -> {
                AppUpdateItem(connected = conn is ConnState.Connected)

                run {
                    val server = meta?.let {
                        appString(R.string.screen_settings_031, it.version, it.host) +
                            (it.startedAt?.let { at -> appString(R.string.screen_settings_032) + serverStartedText(at) } ?: "")
                    } ?: ""
                    Text(
                        stringResource(R.string.screen_settings_033, appVersion(context), server),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier.padding(16.dp),
                    )
                }
            }
        }
    }

    var category by rememberSaveable { mutableStateOf(SettingsCategory.Connection) }
    BackScaffold(R.string.screen_settings_001, onBack, R.string.screen_settings_002) { pad ->
        BoxWithConstraints(Modifier.padding(pad).fillMaxSize(), contentAlignment = Alignment.TopCenter) {
            if (maxWidth >= 900.dp) {
                Row(
                    Modifier.widthIn(max = 1200.dp).fillMaxSize().padding(horizontal = 16.dp, vertical = 12.dp),
                    horizontalArrangement = Arrangement.spacedBy(20.dp),
                ) {
                    Surface(
                        modifier = Modifier.width(240.dp).fillMaxHeight(),
                        shape = RoundedCornerShape(20.dp),
                        color = MaterialTheme.colorScheme.surfaceContainerLow,
                    ) {
                        Column(
                            Modifier.verticalScroll(rememberScrollState()).padding(12.dp),
                            verticalArrangement = Arrangement.spacedBy(4.dp),
                        ) {
                            SettingsCategory.entries.forEach { item ->
                                NavigationDrawerItem(
                                    label = { Text(item.title()) },
                                    selected = category == item,
                                    onClick = { category = item },
                                    icon = { Icon(item.icon, contentDescription = null) },
                                )
                            }
                        }
                    }
                    key(category) {
                        Column(
                            Modifier.weight(1f).fillMaxHeight().verticalScroll(rememberScrollState())
                                .padding(start = 4.dp, end = 8.dp, bottom = 16.dp),
                            verticalArrangement = Arrangement.spacedBy(ListItemDefaults.SegmentedGap),
                        ) {
                            Text(
                                category.title(),
                                style = MaterialTheme.typography.headlineSmall,
                                modifier = Modifier.fillMaxWidth().padding(start = 8.dp, top = 4.dp, bottom = 16.dp),
                            )
                            CategoryContent(category)
                        }
                    }
                }
            } else {
                Column(
                    Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = 12.dp),
                    verticalArrangement = Arrangement.spacedBy(ListItemDefaults.SegmentedGap),
                ) {
                    SettingsCategory.entries.forEach { item ->
                        val heading = if (item == SettingsCategory.Connection) Modifier.padding(8.dp)
                            else Modifier.padding(start = 8.dp, top = 16.dp, bottom = 8.dp)
                        SettingsHeading(item.title(), heading)
                        CategoryContent(item)
                    }
                }
            }
        }
    }
    if (showFooterDisplay) {
        FooterDisplayDialog(
            initial = s.footerDisplay,
            onSave = store::setFooterDisplay,
            onDismiss = { showFooterDisplay = false },
            onSaveError = { Toast.makeText(context, appString(R.string.chat_chat_screen_038), Toast.LENGTH_SHORT).show() },
        )
    }
}

@Composable
internal fun settingsToggle(checked: Boolean, onChange: (Boolean) -> Unit): () -> Unit {
    val haptics = rememberHaptics()
    return {
        haptics.toggle(!checked)
        onChange(!checked)
    }
}

@Composable
internal fun SettingsHeading(title: String, modifier: Modifier = Modifier.padding(start = 8.dp, top = 16.dp, bottom = 8.dp)) {
    Text(title, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = modifier)
}

@Composable
private fun SettingsRow(
    title: String,
    icon: ImageVector,
    index: Int,
    count: Int,
    summary: String? = null,
    trailing: (@Composable () -> Unit)? = null,
    prominent: Boolean = false,
    onClick: () -> Unit,
) {
    val supporting: (@Composable () -> Unit)? = if (summary != null) ({ Text(summary) }) else null
    SettingsSegment(title, { Icon(icon, null) }, index, count, supporting, trailing, prominent, onClick = onClick)
}
