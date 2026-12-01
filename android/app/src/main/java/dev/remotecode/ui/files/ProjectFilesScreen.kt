package dev.remotecode.ui.files

import dev.remotecode.ui.common.UiSubmission
import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.combinedClickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.DriveFileMove
import androidx.compose.material.icons.automirrored.rounded.NoteAdd
import androidx.compose.material.icons.rounded.Add
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.CreateNewFolder
import androidx.compose.material.icons.rounded.Delete
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.MoreVert
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import dev.remotecode.ui.common.AppDropdownMenu as DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.LocalMinimumInteractiveComponentSize
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ConnState
import dev.remotecode.data.ProjectDirectory
import dev.remotecode.data.ProjectEntryInfo
import dev.remotecode.data.ProjectFileEntry
import dev.remotecode.data.ServerConfig
import dev.remotecode.data.connectionIdentity
import dev.remotecode.data.projectChildPath
import dev.remotecode.data.projectFileSize
import dev.remotecode.data.validProjectEntryName
import dev.remotecode.ui.common.FileTypeIcon
import dev.remotecode.ui.common.TextButtonDialog
import dev.remotecode.ui.common.UiRead
import kotlinx.coroutines.launch

private data class ProjectLocation(val directory: ProjectDirectory, val server: ServerConfig)
private data class ProjectMutation(val operation: String, val creation: ProjectLocation? = null)
private data class ProjectSelection(val path: String, val server: ServerConfig?, val root: String?)

private suspend fun UiRead.loadProjectDirectory(sessionId: String, path: String, query: String, target: ServerConfig, root: String? = null, onLoaded: (ProjectDirectory) -> Unit) =
    load(waitMs = if (query.isNotBlank()) 300 else 0) {
        val directory = RemoteCodeApp.instance.repository.api.projectFiles(sessionId, path, expectedServer = target, query = query)
        check(root == null || directory.root == root) { appString(R.string.screen_project_files_050) }
        onLoaded(directory)
    }

@Composable
fun ProjectFilesScreen(sessionId: String, onBack: () -> Unit, onEdit: (String) -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val settings by repo.settings.collectAsState()
    val connection by repo.connection.collectAsState()
    val targetIdentity by repo.activeServerIdentity.collectAsState()
    val connected = connection is ConnState.Connected
    // A file editor covers this destination. Keep the browser position in its back stack state.
    val browserServer = remember(settings?.server) { settings?.server?.connectionIdentity() }
    var path by key(sessionId, browserServer) { rememberSaveable { mutableStateOf("") } }
    var query by key(sessionId, browserServer) { rememberSaveable { mutableStateOf("") } }
    val listState = key(sessionId, browserServer, path, query) { rememberLazyListState() }
    var location by remember(sessionId, targetIdentity) { mutableStateOf<ProjectLocation?>(null) }
    val listing = remember { UiRead(R.string.screen_project_files_001) }
    var refresh by remember { mutableIntStateOf(0) }
    var addMenu by remember(sessionId, targetIdentity) { mutableStateOf(false) }
    var mutation by remember(sessionId, targetIdentity) { mutableStateOf<ProjectMutation?>(null) }
    var input by remember(sessionId, targetIdentity) { mutableStateOf("") }
    var mutationError by remember(sessionId, targetIdentity) { mutableStateOf<String?>(null) }
    var selected by remember(sessionId, targetIdentity) { mutableStateOf<ProjectSelection?>(null) }
    var selectedInfo by remember(sessionId, targetIdentity) { mutableStateOf<ProjectEntryInfo?>(null) }
    var menuOpen by remember(sessionId, targetIdentity) { mutableStateOf(false) }
    val entryRead = remember(sessionId, targetIdentity) { UiRead(R.string.screen_project_files_003) }
    var entryReload by remember { mutableIntStateOf(0) }
    var pickingFolder by remember(sessionId, targetIdentity) { mutableStateOf(false) }
    val scope = rememberCoroutineScope()
    val save = remember { UiSubmission(scope) }
    val snackbar = remember { SnackbarHostState() }
    val haptics = dev.remotecode.ui.common.rememberHaptics()

    fun clearSelection() {
        menuOpen = false; selected = null; selectedInfo = null; pickingFolder = false
        if (mutation?.creation == null) mutation = null
    }
    fun go(next: String) { if (!save.running) { clearSelection(); path = next; query = ""; location = null } }
    fun back() { if (!save.running) { if (path.isNotEmpty()) go(path.substringBeforeLast('/', "")) else onBack() } }
    fun select(entry: ProjectFileEntry) { haptics.context(); selected = ProjectSelection(entry.path, location?.server, location?.directory?.root); selectedInfo = null; entryRead.error = null; entryReload++; menuOpen = true }
    fun open(entry: ProjectFileEntry) { if (entry.kind == "dir") go(entry.path) else onEdit(entry.path) }
    fun startMutation(operation: String) {
        val creation = if (operation == "file" || operation == "dir") location ?: return else null
        val info = if (creation == null) selectedInfo ?: return else null
        if (creation != null) addMenu = false else menuOpen = false
        input = if (operation == "rename") info?.name.orEmpty() else info?.path.orEmpty()
        mutationError = null
        mutation = ProjectMutation(operation, creation)
    }
    fun <T> mutate(target: ServerConfig, failure: Int, request: suspend () -> T, apply: (T) -> Unit) {
        save.launch(onStart = { mutationError = null }, onError = { mutationError = it.message ?: appString(failure) }) {
            val result = request()
            if (repo.api.server?.connectionIdentity() == target.connectionIdentity()) apply(result)
        }
    }
    fun refreshGit() { scope.launch { runCatching { repo.refreshGit(sessionId, force = true) } } }
    BackHandler {
        val pending = mutation
        if (pending != null && pending.creation == null && !save.running) mutation = null else back()
    }

    LaunchedEffect(sessionId, targetIdentity, path, refresh, connected, query) {
        if (!connected) { listing.loading = false; return@LaunchedEffect }
        val target = repo.api.server ?: return@LaunchedEffect
        listing.loadProjectDirectory(sessionId, path, query, target) { location = ProjectLocation(it, target) }
    }
    LaunchedEffect(selected, entryReload, connected) {
        val (entryPath, target, root) = selected ?: return@LaunchedEffect
        if (!connected || target == null || root == null) return@LaunchedEffect
        entryRead.load {
            val info = repo.api.projectEntry(sessionId, entryPath, expectedServer = target)
            if (info.root != root) throw IllegalStateException(appString(R.string.screen_project_files_002))
            selectedInfo = info
        }
    }

    val dir = location?.directory
    val browsing = connected && !listing.loading && !save.running
    BackScaffold(
        ::back, R.string.screen_project_files_005, modifier = Modifier.imePadding(), enabled = !save.running, snackbar = snackbar,
        title = { Text(stringResource(R.string.screen_project_files_004), maxLines = 1, overflow = TextOverflow.Ellipsis, style = MaterialTheme.typography.titleMedium) },
        actions = {
            IconButton(onClick = { refresh++ }, enabled = browsing) { Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_project_files_006)) }
            Box {
                IconButton(onClick = { addMenu = true }, enabled = browsing && dir != null) { Icon(Icons.Rounded.Add, stringResource(R.string.screen_project_files_007)) }
                DropdownMenu(expanded = addMenu, onDismissRequest = { addMenu = false }) {
                    DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_008)) }, leadingIcon = { Icon(Icons.AutoMirrored.Rounded.NoteAdd, null) }, enabled = browsing, onClick = { startMutation("file") })
                    DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_009)) }, leadingIcon = { Icon(Icons.Rounded.CreateNewFolder, null) }, enabled = browsing, onClick = { startMutation("dir") })
                }
            }
        },
    ) { padding ->
        Column(Modifier.fillMaxSize().padding(padding)) {
            dir?.let { directory ->
                Text(directory.root, Modifier.padding(horizontal = 12.dp, vertical = 2.dp), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
                ProjectBreadcrumbs(directory.path, !save.running) { go(it) }
            }
            CompactFileSearch(query, enabled = !save.running) { query = it }
            dir?.let { directory ->
                val counts = buildList {
                    if (directory.folderCount >= 0) add(appString(R.string.screen_project_files_010, directory.folderCount))
                    if (directory.fileCount >= 0) add(appString(R.string.screen_project_files_011, directory.fileCount))
                    if (query.isNotBlank()) add(appString(R.string.screen_project_files_012, if (directory.matchingCount >= 0) directory.matchingCount.toString() else "${directory.entries.size}${if (directory.truncated) "+" else ""}"))
                }
                if (counts.isNotEmpty()) Text(counts.joinToString(" · "), Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 2.dp), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            if (!connected) Text(stringResource(R.string.screen_project_files_013), Modifier.padding(12.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            listing.error?.let {
                Text(it, Modifier.padding(12.dp), color = MaterialTheme.colorScheme.error)
                Button(onClick = { refresh++ }, enabled = connected, modifier = Modifier.padding(horizontal = 12.dp)) { Text(stringResource(R.string.screen_project_files_014)) }
            }
            if (listing.loading) Box(Modifier.fillMaxWidth().padding(4.dp), contentAlignment = Alignment.Center) { LoadingIndicator(Modifier.size(24.dp)) }
            if (dir != null && listing.error == null) {
                val entries = dir.entries
                LazyColumn(Modifier.weight(1f), state = listState, contentPadding = PaddingValues(bottom = 12.dp)) {
                    if (dir.truncated) item { Text(stringResource(R.string.screen_project_files_015), Modifier.padding(12.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
                    if (entries.isEmpty()) item { Text(if (query.isBlank()) appString(R.string.screen_project_files_016) else appString(R.string.screen_project_files_017), Modifier.padding(16.dp), color = MaterialTheme.colorScheme.onSurfaceVariant) }
                    items(entries, key = { it.path }) { entry ->
                        Box {
                            Row(
                                Modifier.fillMaxWidth().combinedClickable(
                                    enabled = browsing, role = Role.Button,
                                    onClick = { open(entry) }, onLongClick = { select(entry) }, onLongClickLabel = appString(R.string.screen_project_files_018),
                                ).heightIn(min = 48.dp).padding(start = 12.dp, end = 4.dp, top = 5.dp, bottom = 5.dp),
                                verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp),
                            ) {
                                FileTypeIcon(entry.name, Modifier.size(20.dp), directory = entry.kind == "dir")
                                Text(entry.name, Modifier.weight(1f), style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                                if (entry.kind != "dir") Text(projectFileSize(entry.size), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                                CompositionLocalProvider(LocalMinimumInteractiveComponentSize provides 0.dp) {
                                    IconButton(onClick = { select(entry) }, enabled = browsing, modifier = Modifier.size(36.dp)) { Icon(Icons.Rounded.MoreVert, stringResource(R.string.screen_project_files_019, entry.name), Modifier.size(18.dp)) }
                                }
                            }
                            HorizontalDivider(color = MaterialTheme.colorScheme.outlineVariant.copy(alpha = 0.3f))
                            DropdownMenu(expanded = menuOpen && selected?.path == entry.path, onDismissRequest = { menuOpen = false }) {
                                Text(entry.name, Modifier.padding(horizontal = 16.dp, vertical = 6.dp).widthIn(max = 260.dp), style = MaterialTheme.typography.titleSmall, maxLines = 2, overflow = TextOverflow.Ellipsis)
                                val info = selectedInfo
                                if (entryRead.loading) Text(stringResource(R.string.screen_project_files_020), Modifier.padding(horizontal = 16.dp, vertical = 4.dp), style = MaterialTheme.typography.bodySmall)
                                if (info?.kind == "dir" && (info.fileCount != null || info.folderCount != null)) Text(stringResource(R.string.screen_project_files_021, info.folderCount ?: 0, info.fileCount ?: 0), Modifier.padding(horizontal = 16.dp, vertical = 4.dp), style = MaterialTheme.typography.bodySmall)
                                entryRead.error?.let { message ->
                                    Text(message, Modifier.padding(horizontal = 16.dp, vertical = 4.dp).widthIn(max = 260.dp), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error)
                                    DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_014)) }, leadingIcon = { Icon(Icons.Rounded.Refresh, null) }, onClick = { entryReload++ })
                                }
                                DropdownMenuItem(text = { Text(if (entry.kind == "dir") appString(R.string.screen_project_files_022) else appString(R.string.screen_project_files_023)) }, leadingIcon = { Icon(if (entry.kind == "dir") Icons.Rounded.Folder else Icons.Rounded.Edit, null) }, enabled = browsing, onClick = { menuOpen = false; open(entry) })
                                val ready = connected && info != null && !entryRead.loading && entryRead.error == null && !save.running
                                DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_024)) }, leadingIcon = { Icon(Icons.Rounded.Edit, null) }, enabled = ready, onClick = { startMutation("rename") })
                                DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_025)) }, leadingIcon = { Icon(Icons.Rounded.ContentCopy, null) }, enabled = ready, onClick = { startMutation("copy") })
                                DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_026)) }, leadingIcon = { Icon(Icons.AutoMirrored.Rounded.DriveFileMove, null) }, enabled = ready, onClick = { startMutation("move") })
                                DropdownMenuItem(text = { Text(stringResource(R.string.screen_project_files_027), color = MaterialTheme.colorScheme.error) }, leadingIcon = { Icon(Icons.Rounded.Delete, null, tint = MaterialTheme.colorScheme.error) }, enabled = ready, onClick = { startMutation("delete") })
                            }
                        }
                    }
                }
            }
        }
    }

    val pending = mutation
    pending?.creation?.let { source ->
        val kind = pending.operation
        AlertDialog(
            onDismissRequest = { if (!save.running) mutation = null }, title = { Text(if (kind == "dir") appString(R.string.screen_project_files_009) else appString(R.string.screen_project_files_008)) },
            text = { Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(value = input, onValueChange = { input = it }, label = { Text(stringResource(R.string.screen_project_files_028)) }, singleLine = true, enabled = !save.running, isError = input.isNotBlank() && !validProjectEntryName(input))
                mutationError?.let { Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall) }
            } },
            confirmButton = { TextButton(enabled = connected && !save.running && validProjectEntryName(input), onClick = {
                val (dir, target) = source
                mutate(target, R.string.screen_project_files_029, request = {
                    repo.api.createProjectEntry(sessionId, dir.root, projectChildPath(dir.path, input), kind, expectedServer = target)
                }) { result ->
                    mutation = null; query = ""
                    refreshGit()
                    save.finish()
                    if (kind == "dir") go(result.path) else { refresh++; onEdit(result.path) }
                }
            }) { Text(if (save.running) appString(R.string.screen_project_files_030) else appString(R.string.screen_project_files_031)) } },
            dismissButton = { TextButton(onClick = { mutation = null }, enabled = !save.running) { Text(stringResource(R.string.screen_project_files_032)) } },
        )
    }

    val info = selectedInfo
    val operation = pending?.takeIf { it.creation == null }?.operation
    if (operation != null && info != null) {
        val title = when (operation) { "rename" -> appString(R.string.screen_project_files_024); "copy" -> appString(R.string.screen_project_files_025); "move" -> appString(R.string.screen_project_files_026); else -> appString(R.string.screen_project_files_027) }
        val valid = if (operation == "rename") validProjectEntryName(input) else input.isNotBlank() && input.none { it.code < 32 }
        AlertDialog(
            onDismissRequest = { if (!save.running) mutation = null }, icon = { Icon(if (operation == "delete") Icons.Rounded.Delete else if (operation == "copy") Icons.Rounded.ContentCopy else if (operation == "move") Icons.AutoMirrored.Rounded.DriveFileMove else Icons.Rounded.Edit, null) },
            title = { Text(if (operation == "rename") appString(R.string.screen_project_files_024) else appString(R.string.screen_project_files_033, info.name, title), maxLines = 2, overflow = TextOverflow.Ellipsis) },
            text = { Column(Modifier.verticalScroll(rememberScrollState()), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(info.path, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                if (operation == "delete") {
                    Text(if (info.symlink) appString(R.string.screen_project_files_034) else if (info.kind == "dir") appString(R.string.screen_project_files_035) else appString(R.string.screen_project_files_036))
                    if (info.kind == "dir" && !info.symlink && (info.fileCount != null || info.folderCount != null)) Text(stringResource(R.string.screen_project_files_021, info.folderCount ?: 0, info.fileCount ?: 0), style = MaterialTheme.typography.bodySmall)
                } else {
                    OutlinedTextField(value = input, onValueChange = { input = it }, label = { Text(if (operation == "rename") appString(R.string.screen_project_files_037) else appString(R.string.screen_project_files_038)) }, singleLine = true, enabled = !save.running, isError = !valid)
                    if (operation != "rename") {
                        Text(stringResource(R.string.screen_project_files_039), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                        TextButton(onClick = { pickingFolder = true }, enabled = connected && !save.running) { Icon(Icons.Rounded.Folder, null, Modifier.size(18.dp)); Text(stringResource(R.string.screen_project_files_040)) }
                    }
                }
                mutationError?.let { Text(it, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.error) }
            } },
            confirmButton = { TextButton(enabled = connected && !save.running && (operation == "delete" || valid), onClick = {
                val target = selected?.server ?: return@TextButton
                val to = if (operation == "delete") null else if (operation == "rename") projectChildPath(info.path.substringBeforeLast('/', ""), input) else input.trim()
                mutate(target, R.string.screen_project_files_045, request = {
                    repo.api.projectAction(sessionId, info, operation, destination = to, expectedServer = target)
                }) {
                    clearSelection(); query = ""; refresh++
                    refreshGit()
                    scope.launch { snackbar.showSnackbar(when (operation) { "rename" -> appString(R.string.screen_project_files_041); "copy" -> appString(R.string.screen_project_files_042); "move" -> appString(R.string.screen_project_files_043); else -> appString(R.string.screen_project_files_044) }) }
                }
            }) { Text(if (save.running) appString(R.string.screen_project_files_046) else title, color = if (operation == "delete") MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.primary) } },
            dismissButton = { TextButton(onClick = { mutation = null }, enabled = !save.running) { Text(stringResource(R.string.screen_project_files_032)) } },
        )
        if (pickingFolder) ProjectDestinationPicker(sessionId, info.root, selected?.server, info.path.substringBeforeLast('/', ""), onDismiss = { pickingFolder = false }) { folder ->
            val name = input.replace('\\', '/').substringAfterLast('/').takeIf { validProjectEntryName(it) } ?: info.name
            input = projectChildPath(folder, name); pickingFolder = false
        }
    }
}

@Composable
private fun CompactFileSearch(value: String, enabled: Boolean = true, onChange: (String) -> Unit) {
    var focused by remember { mutableStateOf(false) }
    Surface(
        Modifier.fillMaxWidth().padding(horizontal = 12.dp, vertical = 4.dp), shape = MaterialTheme.shapes.small,
        border = BorderStroke(1.dp, if (focused) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outline), color = MaterialTheme.colorScheme.surface,
    ) {
        Row(Modifier.heightIn(min = 48.dp).padding(horizontal = 12.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            Icon(Icons.Rounded.Search, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
            BasicTextField(
                value = value, onValueChange = { onChange(it.take(200)) }, enabled = enabled, singleLine = true,
                textStyle = MaterialTheme.typography.bodyMedium.copy(color = MaterialTheme.colorScheme.onSurface), cursorBrush = SolidColor(MaterialTheme.colorScheme.primary),
                keyboardOptions = KeyboardOptions(autoCorrectEnabled = false), modifier = Modifier.weight(1f).padding(vertical = 8.dp).onFocusChanged { focused = it.isFocused },
                decorationBox = { inner -> Box { if (value.isEmpty()) Text(stringResource(R.string.screen_project_files_047), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis); inner() } },
            )
            if (value.isNotEmpty()) CompositionLocalProvider(LocalMinimumInteractiveComponentSize provides 0.dp) {
                IconButton(onClick = { onChange("") }, enabled = enabled, modifier = Modifier.size(32.dp)) { Icon(Icons.Rounded.Close, stringResource(R.string.screen_project_files_048), Modifier.size(18.dp)) }
            }
        }
    }
}

@Composable
private fun ProjectBreadcrumbs(path: String, enabled: Boolean, onGo: (String) -> Unit) {
    CompositionLocalProvider(LocalMinimumInteractiveComponentSize provides 0.dp) {
        Row(Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()).padding(horizontal = 6.dp), verticalAlignment = Alignment.CenterVertically) {
            TextButton(onClick = { onGo("") }, enabled = enabled, contentPadding = PaddingValues(horizontal = 6.dp, vertical = 0.dp), modifier = Modifier.heightIn(min = 32.dp)) { Icon(Icons.Rounded.Folder, null, Modifier.size(16.dp)); Text(stringResource(R.string.screen_project_files_049), style = MaterialTheme.typography.labelMedium) }
            var prefix = ""
            path.split('/').filter { it.isNotEmpty() }.forEach { segment ->
                prefix = projectChildPath(prefix, segment); val target = prefix
                Text("/", style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                TextButton(onClick = { onGo(target) }, enabled = enabled, contentPadding = PaddingValues(horizontal = 6.dp, vertical = 0.dp), modifier = Modifier.heightIn(min = 32.dp)) { Text(segment, style = MaterialTheme.typography.labelMedium) }
            }
        }
    }
}

@Composable
private fun ProjectDestinationPicker(sessionId: String, root: String, server: ServerConfig?, initialPath: String, onDismiss: () -> Unit, onChoose: (String) -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val connection by repo.connection.collectAsState()
    val connected = connection is ConnState.Connected
    var path by remember { mutableStateOf(initialPath) }
    var query by remember { mutableStateOf("") }
    var directory by remember { mutableStateOf<ProjectDirectory?>(null) }
    val listing = remember { UiRead(R.string.screen_project_files_001) }
    var retry by remember { mutableIntStateOf(0) }
    fun go(next: String) { path = next; query = ""; directory = null }
    LaunchedEffect(path, query, retry, connected) {
        if (!connected || server == null) { listing.loading = false; return@LaunchedEffect }
        listing.loadProjectDirectory(sessionId, path, query, server, root) { directory = it }
    }
    TextButtonDialog(
        onDismiss = onDismiss,
        title = stringResource(R.string.screen_project_files_051),
        confirmLabel = R.string.screen_project_files_055,
        dismissLabel = R.string.screen_project_files_032,
        enabled = connected && directory != null && !listing.loading && listing.error == null,
        onConfirm = { onChoose(directory!!.path) },
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
            ProjectBreadcrumbs(path, !listing.loading, ::go)
            CompactFileSearch(query) { query = it }
            if (listing.loading) Box(Modifier.fillMaxWidth(), contentAlignment = Alignment.Center) { LoadingIndicator(Modifier.size(24.dp)) }
            listing.error?.let { Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall); TextButton(onClick = { retry++ }) { Text(stringResource(R.string.screen_project_files_052)) } }
            val folders = directory?.entries.orEmpty().filter { it.kind == "dir" }
            LazyColumn(Modifier.fillMaxWidth().heightIn(max = 260.dp)) {
                if (directory?.truncated == true) item { Text(stringResource(R.string.screen_project_files_053), style = MaterialTheme.typography.bodySmall) }
                if (!listing.loading && folders.isEmpty() && listing.error == null) item { Text(stringResource(R.string.screen_project_files_054), Modifier.padding(8.dp), style = MaterialTheme.typography.bodySmall) }
                items(folders, key = { it.path }) { folder ->
                    Row(Modifier.fillMaxWidth().combinedClickable(enabled = !listing.loading, onClick = { go(folder.path) }).heightIn(min = 48.dp).padding(horizontal = 8.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Icon(Icons.Rounded.Folder, null, Modifier.size(20.dp)); Text(folder.name, style = MaterialTheme.typography.bodyMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
            }
        }
    }
}
