package dev.remotecode.ui.sessions

import dev.remotecode.R
import dev.remotecode.ui.common.UiSubmission
import dev.remotecode.ui.common.ConnectedToggleGroup

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AccountTree
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.FolderOpen
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialShapes
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.toShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.Providers
import dev.remotecode.data.SessionInfo
import dev.remotecode.ui.common.AppModalBottomSheet
import dev.remotecode.ui.common.SegmentedRow
import dev.remotecode.ui.common.ShapedDecorativeIcon
import dev.remotecode.ui.common.moveNewSessionDraftToChat
import dev.remotecode.ui.common.relativeTime
import dev.remotecode.ui.common.shortPath
import kotlinx.coroutines.launch

private data class FolderChoice(val path: String, val name: String, val sub: String, val git: Boolean, val favorite: Boolean)

@Composable
fun NewSessionSheet(provider: String, onDismiss: () -> Unit, onCreated: (SessionInfo) -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val meta by repo.meta.collectAsState()
    val settings by repo.settings.collectAsState()
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var selected by rememberSaveable { mutableStateOf(provider) }
    var cwd by rememberSaveable { mutableStateOf(settings?.lastCwd ?: "") }
    val create = remember { UiSubmission(scope) }
    var error by remember { mutableStateOf<String?>(null) }
    var picking by remember { mutableStateOf(false) }
    var showAll by remember { mutableStateOf(false) }

    val folders = rememberSessionFolders(repo.api) { d ->
        if (cwd.isBlank()) cwd = d.favorites.firstOrNull()?.path ?: d.recent.firstOrNull()?.path ?: d.home
    }
    val dirs = folders.info

    val favorites = dirs?.favorites.orEmpty().map {
        FolderChoice(it.path, sessionFolderName(it.path, it.name), shortPath(sessionFolderParent(it.path), 3), it.git, true)
    }
    val favKeys = folders.favoritePaths
    val recent = dirs?.recent.orEmpty()
        .filter { it.path.lowercase() !in favKeys }
        .map { r ->
            val who = r.providers.joinToString("/") { Providers.label(it) }
            val subtitle = listOf(shortPath(sessionFolderParent(r.path), 3), who, relativeTime(r.lastUsed))
                .filter { it.isNotBlank() }.joinToString(" · ")
            FolderChoice(r.path, sessionFolderName(r.path, r.name), subtitle, r.git, false)
        }
    val choices = favorites + if (showAll) recent else recent.take(6)

    val available = meta?.providers?.get(selected)?.available != false

    AppModalBottomSheet(onDismiss) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 16.dp)
                .padding(bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(stringResource(R.string.screen_new_session_sheet_001), style = MaterialTheme.typography.headlineSmall, modifier = Modifier.padding(horizontal = 4.dp))

            ConnectedToggleGroup(
                Providers.all, selected = { selected == it }, onSelect = { selected = it },
                // 長い名前を一行に収めるため幅を広げる。
                buttonModifier = { Modifier.weight(if (it == Providers.ANTIGRAVITY) 1.45f else 1f).semantics { role = Role.RadioButton } },
                padding = androidx.compose.foundation.layout.PaddingValues(horizontal = 10.dp),
            ) { provider ->
                dev.remotecode.ui.common.BrandIcon(provider, 18.dp)
                Spacer(Modifier.size(6.dp))
                Text(Providers.label(provider), maxLines = 1, softWrap = false, overflow = TextOverflow.Ellipsis)
            }
            if (!available) Text(stringResource(R.string.screen_new_session_sheet_002, Providers.label(selected)), color = MaterialTheme.colorScheme.error)

            Surface(
                color = MaterialTheme.colorScheme.secondaryContainer,
                shape = MaterialTheme.shapes.extraLarge,
                onClick = { picking = true },
            ) {
                Row(Modifier.fillMaxWidth().padding(14.dp), verticalAlignment = Alignment.CenterVertically) {
                    ShapedDecorativeIcon(
                        Icons.Rounded.FolderOpen, MaterialShapes.Cookie4Sided.toShape(), 48.dp,
                        MaterialTheme.colorScheme.secondary, MaterialTheme.colorScheme.onSecondary,
                    )
                    Spacer(Modifier.size(14.dp))
                    Column(Modifier.weight(1f)) {
                        Text(stringResource(R.string.screen_new_session_sheet_003), style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSecondaryContainer)
                        Text(
                            if (cwd.isBlank()) appString(R.string.screen_new_session_sheet_004) else sessionFolderName(cwd),
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (cwd.isNotBlank()) {
                            Text(cwd, style = MaterialTheme.typography.bodySmall, maxLines = 1, overflow = TextOverflow.StartEllipsis, color = MaterialTheme.colorScheme.onSecondaryContainer)
                        }
                    }
                    TextButton(onClick = { picking = true }) { Text(stringResource(R.string.screen_new_session_sheet_005)) }
                }
            }

            if (dirs == null) {
                Box(Modifier.fillMaxWidth().height(72.dp), contentAlignment = Alignment.Center) { LoadingIndicator() }
            } else if (choices.isNotEmpty()) {
                Text(stringResource(R.string.screen_new_session_sheet_006), style = MaterialTheme.typography.titleSmall, modifier = Modifier.padding(start = 4.dp, top = 4.dp))
                Column(verticalArrangement = Arrangement.spacedBy(ListItemDefaults.SegmentedGap)) {
                    choices.forEachIndexed { i, c ->
                        val isSel = c.path.equals(cwd, ignoreCase = true)
                        SegmentedRow(
                            c.name, i, choices.size,
                            onClick = { cwd = c.path },
                            containerColor = if (isSel) MaterialTheme.colorScheme.primaryContainer else MaterialTheme.colorScheme.surfaceContainerHigh,
                            leadingContent = {
                                Icon(
                                    if (isSel) Icons.Rounded.CheckCircle else if (c.git) Icons.Rounded.AccountTree else Icons.Rounded.Folder,
                                    null,
                                    tint = if (isSel) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
                                )
                            },
                            supportingContent = { Text(c.sub, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                            trailingContent = {
                                FavoriteFolderButton(folders, scope, c.path, c.favorite)
                            },
                        )
                    }
                }
                if (!showAll && recent.size > 6) {
                    TextButton(onClick = { showAll = true }) { Text(stringResource(R.string.screen_new_session_sheet_009, recent.size)) }
                }
            }

            error?.let { Text(it, color = MaterialTheme.colorScheme.error) }
            Button(
                onClick = {
                    create.launch(onStart = { error = null }, onError = { error = it.message }, catchCancellation = true) {
                        val folder = cwd.trim()
                        val sessionProvider = selected
                        val s = repo.api.createSession(
                            sessionProvider, folder, mode = "", text = "", images = emptyList(),
                            thinking = settings?.thinking ?: "full",
                        )
                        repo.settingsStore.rememberNewSession(sessionProvider, folder)
                        moveNewSessionDraftToChat(context, s.id)
                        onCreated(s)
                    }
                },
                enabled = !create.running && cwd.isNotBlank(),
                shapes = ButtonDefaults.shapes(),
                modifier = Modifier.fillMaxWidth().height(56.dp),
            ) {
                if (create.running) LoadingIndicator(Modifier.size(28.dp), color = MaterialTheme.colorScheme.onPrimary)
                else Text(stringResource(R.string.screen_new_session_sheet_014, Providers.label(selected)))
            }
        }
    }

    if (picking) {
        DirectoryPicker(
            start = cwd,
            onDismiss = { picking = false },
            onPick = { cwd = it; picking = false; scope.launch { folders.reload() } },
        )
    }
}
