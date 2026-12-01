package dev.remotecode.ui.sessions

import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.ui.common.ConfirmationDialog
import dev.remotecode.R
import dev.remotecode.ui.common.FullWidthDialog

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.KeyboardArrowRight
import androidx.compose.material.icons.rounded.AccountTree
import androidx.compose.material.icons.rounded.ArrowUpward
import androidx.compose.material.icons.rounded.CreateNewFolder
import androidx.compose.material.icons.rounded.Edit
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.Search
import androidx.compose.material.icons.rounded.Star
import androidx.compose.material.icons.rounded.StarOutline
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.SuggestionChip
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.Api
import dev.remotecode.data.DirsInfo
import dev.remotecode.data.FsListing
import dev.remotecode.ui.common.UiRead
import dev.remotecode.ui.theme.Mono
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch

@Composable
fun DirectoryPicker(start: String, onDismiss: () -> Unit, onPick: (String) -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val scope = rememberCoroutineScope()
    var path by remember { mutableStateOf(start) }
    var listing by remember { mutableStateOf<FsListing?>(null) }
    val directoryRead = remember { UiRead(initiallyLoading = true) { throw it } }
    var filter by remember { mutableStateOf("") }
    val folders = rememberSessionFolders(repo.api)
    var typing by remember { mutableStateOf(false) }
    var creating by remember { mutableStateOf(false) }

    LaunchedEffect(path) {
        directoryRead.load {
            filter = ""
            runCatching { repo.api.fs(path) }.onSuccess { listing = it }.onFailure { e ->
                directoryRead.error = e.message
                if (listing == null && path.isNotEmpty()) path = ""
            }
        }
    }
    val dirs = folders.info
    val favKeys = folders.favoritePaths

    FullWidthDialog(onDismiss) {
        Surface(Modifier.fillMaxSize()) {
            BackScaffold(
                R.string.screen_directory_picker_001, onDismiss, R.string.screen_directory_picker_002,
                actions = {
                    IconButton(onClick = { typing = true }) { Icon(Icons.Rounded.Edit, stringResource(R.string.screen_directory_picker_003)) }
                    val parent = listing?.parent
                    if (parent != null) IconButton(onClick = { path = parent }) { Icon(Icons.Rounded.ArrowUpward, stringResource(R.string.screen_directory_picker_004)) }
                },
                bottomBar = {
                    val current = listing?.path.orEmpty()
                    Row(
                        Modifier.fillMaxWidth().navigationBarsPadding().padding(16.dp),
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        OutlinedButton(onClick = { creating = true }, enabled = current.isNotEmpty(), shapes = ButtonDefaults.shapes()) {
                            ButtonIconLabel(Icons.Rounded.CreateNewFolder, stringResource(R.string.screen_directory_picker_005), spacing = 6.dp)
                        }
                        Button(
                            onClick = { onPick(current) },
                            enabled = current.isNotEmpty(),
                            shapes = ButtonDefaults.shapes(),
                            modifier = Modifier.weight(1f),
                        ) { Text(if (current.isEmpty()) appString(R.string.screen_directory_picker_006) else appString(R.string.screen_directory_picker_007), maxLines = 1) }
                    }
                },
            ) { pad ->
                Column(Modifier.padding(pad).fillMaxSize()) {
                    val cs = sessionFolderBreadcrumbs(listing?.path.orEmpty())
                    LazyRow(contentPadding = PaddingValues(horizontal = 12.dp), verticalAlignment = Alignment.CenterVertically) {
                        item {
                            TextButton(onClick = { path = "" }) { Text("PC") }
                        }
                        itemsIndexed(cs) { i, (name, p) ->
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                Icon(Icons.AutoMirrored.Rounded.KeyboardArrowRight, null, Modifier.size(16.dp), tint = MaterialTheme.colorScheme.onSurfaceVariant)
                                TextButton(onClick = { path = p }, enabled = i < cs.lastIndex) { Text(name, fontFamily = Mono, maxLines = 1) }
                            }
                        }
                    }
                    val quick = dirs?.favorites.orEmpty().map { sessionFolderName(it.path, it.name) to it.path } +
                        if (listing?.path.isNullOrEmpty()) {
                            dirs?.roots.orEmpty().map { sessionFolderName(it.path, it.name) to it.path }
                        } else emptyList()
                    if (quick.isNotEmpty()) {
                        LazyRow(contentPadding = PaddingValues(horizontal = 16.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            items(quick) { (name, p) ->
                                if (p.lowercase() in favKeys) {
                                    AssistChip(onClick = { path = p }, label = { Text(name, maxLines = 1) }, leadingIcon = { Icon(Icons.Rounded.Star, null, Modifier.size(16.dp)) })
                                } else {
                                    SuggestionChip(onClick = { path = p }, label = { Text(name, maxLines = 1) })
                                }
                            }
                        }
                    }
                    val all = listing?.dirs.orEmpty()
                    if (all.size > 10) {
                        SessionSearchField(filter, { filter = it }, R.string.screen_directory_picker_008,
                            Modifier.padding(horizontal = 16.dp, vertical = 6.dp))
                    }
                    Box(Modifier.fillMaxSize()) {
                        val shown = all.filter { filter.isBlank() || sessionFolderName(it.path, it.name).contains(filter, ignoreCase = true) }
                        LazyColumn(contentPadding = PaddingValues(bottom = 16.dp)) {
                            directoryRead.error?.let { item { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(16.dp)) } }
                            items(shown, key = { it.path }) { d ->
                                val fav = d.path.lowercase() in favKeys
                                ListItem(
                                    onClick = { path = d.path },
                                    leadingContent = {
                                        Icon(if (d.git) Icons.Rounded.AccountTree else Icons.Rounded.Folder, null, tint = MaterialTheme.colorScheme.primary)
                                    },
                                    supportingContent = if (d.git) ({ Text(stringResource(R.string.screen_directory_picker_009)) }) else null,
                                    trailingContent = {
                                        if (listing?.path.orEmpty().isNotEmpty()) {
                                            FavoriteFolderButton(folders, scope, d.path, fav)
                                        }
                                    },
                                ) { Text(sessionFolderName(d.path, d.name), maxLines = 1, overflow = TextOverflow.Ellipsis) }
                            }
                            if (!directoryRead.loading && shown.isEmpty() && directoryRead.error == null) {
                                item {
                                    Text(
                                        if (filter.isBlank()) appString(R.string.screen_directory_picker_012) else appString(R.string.screen_directory_picker_013),
                                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                                        modifier = Modifier.fillMaxWidth().padding(32.dp),
                                    )
                                }
                            }
                        }
                        if (directoryRead.loading) LoadingIndicator(Modifier.align(Alignment.Center))
                    }
                }
            }
        }
    }

    if (typing) {
        var input by remember { mutableStateOf(listing?.path.orEmpty()) }
        fun openPath() { typing = false; path = input.trim() }
        ConfirmationDialog(
            stringResource(R.string.screen_directory_picker_003),
            stringResource(R.string.screen_directory_picker_014),
            stringResource(R.string.screen_directory_picker_015),
            onDismiss = { typing = false },
            onConfirm = ::openPath,
        ) {
            OutlinedTextField(
                value = input,
                onValueChange = { input = it },
                singleLine = true,
                textStyle = MaterialTheme.typography.bodyMedium.copy(fontFamily = Mono),
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Go),
                keyboardActions = KeyboardActions(onGo = { openPath() }),
            )
        }
    }
    if (creating) {
        var name by remember { mutableStateOf("") }
        var err by remember { mutableStateOf<String?>(null) }
        ConfirmationDialog(
            stringResource(R.string.screen_directory_picker_016),
            stringResource(R.string.screen_directory_picker_018),
            stringResource(R.string.screen_directory_picker_015),
            onDismiss = { creating = false },
            enabled = name.isNotBlank(),
            onConfirm = {
                scope.launch {
                    runCatching { repo.api.mkdir(listing?.path.orEmpty(), name.trim()) }
                        .onSuccess { creating = false; path = it }
                        .onFailure { err = it.message }
                }
            },
        ) {
            Column {
                OutlinedTextField(value = name, onValueChange = { name = it }, singleLine = true, label = { Text(stringResource(R.string.screen_directory_picker_017)) })
                err?.let { Text(it, color = MaterialTheme.colorScheme.error) }
            }
        }
    }
}

@Composable
internal fun SessionSearchField(value: String, onChange: (String) -> Unit, @androidx.annotation.StringRes label: Int, margin: Modifier) {
    OutlinedTextField(
        value, onChange, leadingIcon = { Icon(Icons.Rounded.Search, null) },
        placeholder = { Text(stringResource(label)) }, singleLine = true,
        shape = MaterialTheme.shapes.extraLarge, modifier = Modifier.fillMaxWidth().then(margin),
    )
}

@Composable
internal fun rememberSessionFolders(api: Api, onLoaded: (DirsInfo) -> Unit = {}): SessionFolders {
    val latestOnLoaded by rememberUpdatedState(onLoaded)
    val folders = remember(api) { SessionFolders(api) { latestOnLoaded(it) } }
    LaunchedEffect(folders) { folders.reload() }
    return folders
}

internal class SessionFolders(private val api: Api, private val onLoaded: (DirsInfo) -> Unit) {
    var info by mutableStateOf<DirsInfo?>(null)
        private set
    val favoritePaths by derivedStateOf { info?.favorites.orEmpty().mapTo(mutableSetOf()) { it.path.lowercase() } }

    suspend fun reload() {
        runCatching { api.dirs() }.onSuccess { info = it; onLoaded(it) }
    }

    suspend fun toggle(path: String, favorite: Boolean) {
        runCatching { api.favorite(path, !favorite) }
        reload()
    }
}

@Composable
internal fun FavoriteFolderButton(folders: SessionFolders, scope: CoroutineScope, path: String, favorite: Boolean) {
    IconButton(onClick = { scope.launch { folders.toggle(path, favorite) } }) {
        Icon(
            if (favorite) Icons.Rounded.Star else Icons.Rounded.StarOutline,
            appString(if (favorite) R.string.screen_directory_picker_010 else R.string.screen_directory_picker_011),
            tint = if (favorite) MaterialTheme.colorScheme.tertiary else MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}
