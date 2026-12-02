package dev.remotecode.ui.chat

import dev.remotecode.ui.common.rememberPreviewRead
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.R
import dev.remotecode.ui.common.FullWidthDialog
import dev.remotecode.ui.common.rememberDownloadToast
import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import android.content.Intent
import android.net.Uri
import android.os.Environment
import android.provider.MediaStore
import android.widget.Toast
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.automirrored.rounded.OpenInNew
import androidx.compose.material.icons.rounded.ContentCopy
import androidx.compose.material.icons.rounded.Description
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.Folder
import androidx.compose.material.icons.rounded.Image
import androidx.compose.material.icons.rounded.Info
import androidx.compose.material.icons.rounded.InsertDriveFile
import androidx.compose.material.icons.rounded.Language
import androidx.compose.material.icons.rounded.Share
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveableStateHolder
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.remotecode.ui.theme.Mono
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.LinkFileInfo
import dev.remotecode.data.ServerConfig
import dev.remotecode.data.connectionIdentity
import dev.remotecode.ui.common.MediaStrip
import dev.remotecode.ui.common.VideoPlayerContent
import dev.remotecode.ui.common.writeDeviceMedia
import java.io.OutputStream

private fun isWeb(link: String) = link.startsWith("http://", true) || link.startsWith("https://", true)

private val externalScheme = Regex("^[a-zA-Z][a-zA-Z0-9+.-]{1,}:(?![\\\\/])")

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun LinkSheet(link: String, sessionId: String, onDismiss: () -> Unit) {
    val web = isWeb(link)
    if (!web && (link.startsWith("file:", true) || !externalScheme.containsMatchIn(link))) {
        FileViewer(link, sessionId, onDismiss)
        return
    }
    val state = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = state) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp)
                .padding(bottom = 16.dp)
                .navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            key(web) { ExternalLink(link, web, onDismiss) }
        }
    }
}

@Composable
private fun Header(icon: ImageVector, title: String, sub: String?) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Surface(color = MaterialTheme.colorScheme.secondaryContainer, shape = RoundedCornerShape(14.dp)) {
            Icon(icon, null, Modifier.padding(10.dp).size(22.dp), tint = MaterialTheme.colorScheme.onSecondaryContainer)
        }
        Spacer(Modifier.size(12.dp))
        Column(Modifier.weight(1f)) {
            Text(title, style = MaterialTheme.typography.titleMedium, maxLines = 2, overflow = TextOverflow.Ellipsis)
            if (!sub.isNullOrBlank()) {
                Text(sub, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}

@Composable
private fun Address(text: String) {
    Surface(color = MaterialTheme.colorScheme.surfaceContainerHighest, shape = RoundedCornerShape(12.dp), modifier = Modifier.fillMaxWidth()) {
        SelectionContainer {
            Text(
                text,
                style = MaterialTheme.typography.bodySmall.copy(fontFamily = Mono),
                modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
                maxLines = 4,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

@Composable
private fun ExternalLink(link: String, web: Boolean, onDismiss: () -> Unit) {
    val preview = if (web) rememberPreviewRead(link) { runCatching { RemoteCodeApp.instance.repository.api.webPreview(link) } }.value else null
    val p = preview?.getOrNull()
    if (web) {
        val host = runCatching { Uri.parse(link).host }.getOrNull()
        Header(Icons.Rounded.Language, p?.title ?: host ?: appString(R.string.chat_link_sheet_021), p?.site ?: host)
        when {
            preview == null -> Row(verticalAlignment = Alignment.CenterVertically) {
                LoadingIndicator(Modifier.size(24.dp))
                Spacer(Modifier.size(8.dp))
                Text(stringResource(R.string.chat_link_sheet_020), style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            !p?.description.isNullOrBlank() -> Text(p.description, style = MaterialTheme.typography.bodyMedium, maxLines = 5, overflow = TextOverflow.Ellipsis)
            p == null -> Text(stringResource(R.string.chat_link_sheet_019), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    } else Header(Icons.AutoMirrored.Rounded.OpenInNew, appString(R.string.chat_link_sheet_016), link.substringBefore(':'))
    Address(link)
    if (p != null && p.finalUrl.trimEnd('/') != link.trimEnd('/')) {
        Text(stringResource(R.string.chat_link_sheet_018, p.finalUrl), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant, maxLines = 2, overflow = TextOverflow.Ellipsis)
    }
    val context = LocalContext.current
    val label = if (web) R.string.chat_link_sheet_017 else R.string.chat_link_sheet_015
    Actions(
        primary = appString(label) to Icons.AutoMirrored.Rounded.OpenInNew,
        onPrimary = { openExternal(context, link); onDismiss() },
        copyText = link,
        shareText = link,
    )
}

/** 読み込み中も全画面を保ち、シートを挟まない。 */
@Composable
private fun FileViewer(link: String, sessionId: String, onDismiss: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val sessions by repo.sessions.collectAsState()
    val active by repo.activeServerIdentity.collectAsState()
    val launchEditor = LocalProjectEditor.current
    var server by remember(link, sessionId) { mutableStateOf<ServerConfig?>(null) }
    var manualHex by remember(link, sessionId) { mutableStateOf(false) }
    var details by remember(link, sessionId) { mutableStateOf(false) }
    val viewState = rememberSaveableStateHolder()
    val preview = rememberPreviewRead(link, sessionId, clear = true, failure = { it.message ?: appString(R.string.chat_link_sheet_013) }) {
        val api = repo.api
        val target = server ?: api.server
            ?: throw IllegalStateException(appString(R.string.chat_link_sheet_014))
        server = target
        val expected = target.connectionIdentity()
        val result = api.fileInfo(link, sessionId, expectedServer = target)
        if (api.server?.connectionIdentity() != expected) throw IllegalStateException(appString(R.string.chat_code_viewer_024))
        result
    }
    fun back() {
        when {
            details -> details = false
            manualHex -> manualHex = false
            else -> onDismiss()
        }
    }
    FullWidthDialog(::back, decorFitsSystemWindows = false) {
        val file = preview.value
        val target = server
        val hex = file != null && (file.kind == "binary" || manualHex) && !details && target != null
        if (target != null && active != target.connectionIdentity()) {
            Surface(Modifier.fillMaxSize()) {
                Column(Modifier.systemBarsPadding().padding(16.dp)) {
                    IconButton(onClick = onDismiss) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.chat_close)) }
                    Text(stringResource(R.string.chat_code_viewer_024), color = MaterialTheme.colorScheme.error)
                }
            }
        } else if (file?.kind == "text" && !hex && !details && target != null) {
            val root = sessions.find { it.id == sessionId }?.cwd?.replace('\\', '/')?.trimEnd('/')
            val path = file.path.replace('\\', '/')
            val windows = root != null && ((root.length >= 2 && root[1] == ':') || root.startsWith("//"))
            val inProject = !root.isNullOrBlank() && (path.equals(root, ignoreCase = windows) || path.startsWith(root + "/", ignoreCase = windows))
            viewState.SaveableStateProvider("source") {
                CodeViewerContent(file, sessionId, onDismiss, target, onEdit = if (inProject && !file.truncated && launchEditor != null) ({ onDismiss(); launchEditor(sessionId, file.path) }) else null,
                    onViewHex = { manualHex = true })
            }
        } else if (file?.kind == "video" && file.mediaId != null && target != null && !hex && !details) {
            viewState.SaveableStateProvider("video:${file.path}:${file.size}:${file.mtime}") {
                VideoPlayerContent(file.mediaId, file.name, writeOriginal = fileWriter(file, sessionId, target),
                    onViewHex = { manualHex = true }, onClose = onDismiss)
            }
        } else {
            Surface(Modifier.fillMaxSize()) {
                Column(Modifier.fillMaxSize().systemBarsPadding()) {
                    Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically) {
                        IconButton(onClick = ::back) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.chat_close)) }
                        Text(file?.name ?: link.substringAfterLast('/').substringAfterLast('\\'), modifier = Modifier.weight(1f), style = MaterialTheme.typography.titleMedium, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        if (hex) IconButton(onClick = { details = true }) {
                            Icon(Icons.Rounded.Info, stringResource(R.string.hex_file_details))
                        }
                    }
                    if (hex) {
                        viewState.SaveableStateProvider("hex:${file.path}:${file.size}:${file.mtime}") {
                            HexViewer(file, sessionId, target, onReload = preview.retry)
                        }
                    } else Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(20.dp), verticalArrangement = Arrangement.spacedBy(14.dp)) {
                        if (file != null && target != null) {
                            FileDetails(file, sessionId, target)
                            if (file.exists && file.kind != "dir") OutlinedButton(onClick = {
                                details = false
                                manualHex = file.kind != "binary"
                            }) { Text(stringResource(R.string.file_view_as_hex)) }
                        } else if (preview.error != null) {
                            Text(preview.error, color = MaterialTheme.colorScheme.error)
                            Button(onClick = preview.retry) { Text(stringResource(R.string.chat_link_sheet_012)) }
                        } else {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                LoadingIndicator(Modifier.size(24.dp))
                                Spacer(Modifier.size(8.dp))
                                Text(stringResource(R.string.chat_link_sheet_011), color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun FileDetails(i: LinkFileInfo, sessionId: String, server: ServerConfig) {
    val (saving, download) = rememberRemoteDownload(i, sessionId, server)
    val icon = when (i.kind) {
        "image" -> Icons.Rounded.Image
        "text" -> Icons.Rounded.Description
        "dir" -> Icons.Rounded.Folder
        else -> Icons.Rounded.InsertDriveFile
    }
    val sub = when (i.kind) {
        "missing" -> appString(R.string.chat_link_sheet_010)
        "dir" -> appString(R.string.chat_link_sheet_009)
        else -> listOfNotNull(byteSizeText(i.size), i.line?.let { appString(R.string.chat_link_sheet_008, it) }).joinToString(" · ")
    }
    Header(icon, i.name, sub)
    if (i.kind == "image" && i.mediaId != null) MediaStrip(listOf(i.mediaId), writeOriginal = fileWriter(i, sessionId, server))
    Address(i.path)
    val canSave = i.exists && i.kind != "dir"
    Actions(
        primary = if (canSave) (if (saving) appString(R.string.chat_footer_display_dialog_011) else appString(R.string.chat_link_sheet_007)) to Icons.Rounded.Download else null,
        primaryEnabled = !saving,
        onPrimary = download,
        copyText = i.path,
        copyLabel = appString(R.string.chat_link_sheet_006),
    )
}

@Composable
private fun Actions(
    primary: Pair<String, ImageVector>?,
    primaryEnabled: Boolean = true,
    onPrimary: () -> Unit,
    copyText: String,
    copyLabel: String = appString(R.string.chat_copy),
    shareText: String? = null,
) {
    val context = LocalContext.current
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        if (primary != null) {
            Button(onClick = onPrimary, enabled = primaryEnabled, modifier = Modifier.fillMaxWidth(), contentPadding = ButtonDefaults.ButtonWithIconContentPadding) {
                ButtonIconLabel(primary.second, primary.first)
            }
        }
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            FilledTonalButton(onClick = {
                val cm = context.getSystemService(android.content.ClipboardManager::class.java)
                cm.setPrimaryClip(android.content.ClipData.newPlainText("link", copyText))
                Toast.makeText(context, appString(R.string.chat_link_sheet_005), Toast.LENGTH_SHORT).show()
            }, modifier = Modifier.weight(1f)) {
                ButtonIconLabel(Icons.Rounded.ContentCopy, copyLabel, maxLines = 1)
            }
            if (shareText != null) {
                OutlinedButton(onClick = {
                    val send = Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, shareText)
                    runCatching { context.startActivity(Intent.createChooser(send, null).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }
                }, modifier = Modifier.weight(1f)) {
                    ButtonIconLabel(Icons.Rounded.Share, stringResource(R.string.chat_link_sheet_004), maxLines = 1)
                }
            }
        }
    }
}

private fun openExternal(ctx: android.content.Context, url: String) {
    runCatching { ctx.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(url)).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }
        .onFailure { Toast.makeText(ctx, appString(R.string.chat_link_sheet_003), Toast.LENGTH_SHORT).show() }
}

@Composable
internal fun rememberRemoteDownload(file: LinkFileInfo, sessionId: String, server: ServerConfig) =
    rememberDownloadToast(R.string.chat_code_viewer_015, R.string.chat_code_viewer_014) {
        writeToDownloads(file.name, file.mime, fileWriter(file, sessionId, server))
    }

private fun fileWriter(file: LinkFileInfo, sessionId: String, server: ServerConfig): suspend (OutputStream) -> Unit = {
    RemoteCodeApp.instance.repository.api.downloadFileTo(file.path, sessionId, file.size, server, it)
}

private suspend fun writeToDownloads(name: String, mime: String, write: suspend (OutputStream) -> Unit) =
    writeDeviceMedia(MediaStore.Downloads.EXTERNAL_CONTENT_URI, Environment.DIRECTORY_DOWNLOADS, name, mime, write)

suspend fun saveToDownloads(name: String, mime: String, bytes: ByteArray) {
    writeToDownloads(name, mime) { it.write(bytes) }
}
