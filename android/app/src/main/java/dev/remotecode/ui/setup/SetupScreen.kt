package dev.remotecode.ui.setup

import dev.remotecode.ui.common.rememberUiSubmission
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.ui.common.ShapedDecorativeIcon
import dev.remotecode.R

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import android.content.Intent
import android.net.Uri
import android.widget.Toast
import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.rounded.Computer
import androidx.compose.material.icons.rounded.ContentPaste
import androidx.compose.material.icons.rounded.Download
import androidx.compose.material.icons.rounded.QrCodeScanner
import androidx.compose.material.icons.rounded.Share
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.VisibilityOff
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LargeFlexibleTopAppBar
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialShapes
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.material3.toShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.saveable.rememberSerializable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import dev.remotecode.MainActivity
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.CLEARTEXT_BLOCKED_MESSAGE
import dev.remotecode.data.ServerConfig
import dev.remotecode.data.cleartextBlocked
import dev.remotecode.ui.theme.Mono

private const val SERVER_DOWNLOAD_URL = "https://github.com/lighfu/remote-code/releases/latest"

private fun ServerConfig.manualDraft() = copy(publicUrl = "", composerCredential = null)

@Composable
fun SetupScreen(initial: ServerConfig?, adding: Boolean, canGoBack: Boolean, onBack: () -> Unit, onScan: () -> Boolean, onPair: suspend (ServerConfig) -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val context = LocalContext.current
    val pairing = rememberUiSubmission()
    var draft by rememberSerializable<ServerConfig> {
        mutableStateOf(initial?.manualDraft() ?: ServerConfig("http://", "", ""))
    }
    var showAccess by rememberSaveable { mutableStateOf(initial?.hasAccess == true) }
    var showToken by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<String?>(null) }
    val scroll = TopAppBarDefaults.exitUntilCollapsedScrollBehavior()
    val secretTransformation = if (showToken) VisualTransformation.None else PasswordVisualTransformation()

    fun connect(cfg: ServerConfig) {
        if (cleartextBlocked(cfg.url)) {
            error = CLEARTEXT_BLOCKED_MESSAGE
            return
        }
        pairing.launch(onStart = { error = null }, onError = { error = it.message ?: appString(R.string.screen_setup_001) }) {
            val meta = repo.api.check(cfg)
            onPair(cfg.copy(name = cfg.name.ifBlank { meta.host }))
        }
    }

    fun pasteLink() {
        val cfg = MainActivity.clipboardPairing(context, includeComposerCredential = true)
        if (cfg == null) {
            error = appString(R.string.screen_setup_002)
            return
        }
        draft = cfg.manualDraft()
        showAccess = cfg.hasAccess
        connect(cfg)
    }

    Scaffold(
        modifier = Modifier.nestedScroll(scroll.nestedScrollConnection),
        topBar = {
            LargeFlexibleTopAppBar(
                title = { Text(stringResource(if (adding) R.string.server_picker_add else R.string.screen_setup_003)) },
                navigationIcon = {
                    if (canGoBack) IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.screen_setup_004)) }
                },
                scrollBehavior = scroll,
            )
        },
    ) { pad ->
        Column(
            Modifier
                .fillMaxSize()
                .padding(pad)
                .imePadding()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            ShapedDecorativeIcon(
                Icons.Rounded.Computer, MaterialShapes.SoftBurst.toShape(), 112.dp,
                MaterialTheme.colorScheme.primaryContainer, MaterialTheme.colorScheme.onPrimaryContainer,
                modifier = Modifier.padding(top = 8.dp).align(Alignment.CenterHorizontally),
                iconModifier = Modifier.size(52.dp),
            )
            ServerDownloadCard()
            if (adding) Text(stringResource(R.string.server_picker_add_hint), style = MaterialTheme.typography.bodyMedium)
            PairingButton(Icons.Rounded.QrCodeScanner, stringResource(R.string.screen_setup_006)) {
                error = null
                if (!onScan()) error = appString(R.string.screen_setup_005)
            }
            PairingButton(Icons.Rounded.ContentPaste, stringResource(R.string.screen_setup_007), enabled = !pairing.running, onClick = ::pasteLink)
            for (field in PairingField.entries) {
                if (field.requiresAccess && !showAccess) continue
                key(field) {
                    val style = if (field.requiresAccess) MaterialTheme.typography.bodyMedium else MaterialTheme.typography.bodyLarge
                    OutlinedTextField(
                        value = field.read(draft), onValueChange = { draft = field.write(draft, it.trim()) },
                        label = { Text(field.title?.let { stringResource(it) } ?: field.header) },
                        placeholder = if (field == PairingField.Url) ({ Text("https://〜.trycloudflare.com") }) else null,
                        keyboardOptions = if (field == PairingField.Url) KeyboardOptions(keyboardType = KeyboardType.Uri) else KeyboardOptions.Default,
                        textStyle = style.copy(fontFamily = Mono),
                        visualTransformation = if (field.secret) secretTransformation else VisualTransformation.None,
                        trailingIcon = if (field == PairingField.Token) ({
                            IconButton(onClick = { showToken = !showToken }) {
                                Icon(if (showToken) Icons.Rounded.VisibilityOff else Icons.Rounded.Visibility, if (showToken) appString(R.string.screen_setup_010) else appString(R.string.screen_setup_011))
                            }
                        }) else null,
                        singleLine = true, modifier = Modifier.fillMaxWidth(),
                    )
                }
            }
            error?.let { Text(it, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodyMedium) }
            Button(
                onClick = { connect(draft.copy(url = draft.url.trimEnd('/'), accessId = draft.accessId.trim(), accessSecret = draft.accessSecret.trim())) },
                enabled = !pairing.running && draft.url.length > 8 && draft.token.isNotBlank(),
                modifier = Modifier.fillMaxWidth().height(56.dp),
                shapes = ButtonDefaults.shapes(),
            ) {
                if (pairing.running) LoadingIndicator(Modifier.size(28.dp), color = MaterialTheme.colorScheme.onPrimary) else Text(stringResource(R.string.screen_setup_012))
            }
            Spacer(Modifier.height(24.dp))
        }
    }
}

@Composable
private fun PairingButton(icon: ImageVector, label: String, enabled: Boolean = true, onClick: () -> Unit) {
    FilledTonalButton(
        onClick = onClick,
        enabled = enabled,
        modifier = Modifier.fillMaxWidth().height(56.dp),
        shapes = ButtonDefaults.shapes(),
    ) {
        Icon(icon, null)
        Spacer(Modifier.size(8.dp))
        Text(label)
    }
}

private enum class PairingField(
    val read: (ServerConfig) -> String, val write: (ServerConfig, String) -> ServerConfig,
    @StringRes val title: Int? = null, val header: String = "",
) {
    Url(ServerConfig::url, { cfg, text -> cfg.copy(url = text) }, R.string.screen_setup_008),
    Token(ServerConfig::token, { cfg, text -> cfg.copy(token = text) }, R.string.screen_setup_009),
    AccessId(ServerConfig::accessId, { cfg, text -> cfg.copy(accessId = text) }, header = "CF-Access-Client-Id"),
    AccessSecret(ServerConfig::accessSecret, { cfg, text -> cfg.copy(accessSecret = text) }, header = "CF-Access-Client-Secret");

    val requiresAccess get() = this == AccessId || this == AccessSecret
    val secret get() = this == Token || this == AccessSecret
}

@Composable
private fun ServerDownloadCard() {
    val context = LocalContext.current

    fun open(intent: Intent) {
        runCatching { context.startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }
            .onFailure { Toast.makeText(context, appString(R.string.screen_setup_013), Toast.LENGTH_SHORT).show() }
    }

    Card(
        modifier = Modifier.fillMaxWidth(),
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
    ) {
        Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                Icon(Icons.Rounded.Computer, null, Modifier.size(20.dp), tint = MaterialTheme.colorScheme.primary)
                Text(stringResource(R.string.screen_setup_014), Modifier.weight(1f), style = MaterialTheme.typography.titleSmall)
                Text("Windows x64", style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedButton(
                    onClick = { open(Intent(Intent.ACTION_VIEW, Uri.parse(SERVER_DOWNLOAD_URL))) },
                    modifier = Modifier.weight(1f),
                ) {
                    ButtonIconLabel(Icons.Rounded.Download, stringResource(R.string.screen_setup_015))
                }
                IconButton(onClick = {
                    val send = Intent(Intent.ACTION_SEND)
                        .setType("text/plain")
                        .putExtra(Intent.EXTRA_TEXT, "Remote Code（Windows）\n$SERVER_DOWNLOAD_URL")
                    open(Intent.createChooser(send, appString(R.string.screen_setup_016)))
                }) {
                    Icon(Icons.Rounded.Share, stringResource(R.string.screen_setup_016))
                }
            }
        }
    }
}
