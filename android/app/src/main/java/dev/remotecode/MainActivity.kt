package dev.remotecode

import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.os.SystemClock
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.lifecycle.lifecycleScope
import dev.remotecode.data.ServerConfig
import dev.remotecode.data.composerCredential
import dev.remotecode.data.pairedServer
import dev.remotecode.data.pairedServerId
import dev.remotecode.notify.ConnectionService
import dev.remotecode.ui.AppNav
import dev.remotecode.ui.common.openQrReader
import dev.remotecode.ui.theme.RemoteCodeTheme
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch

internal data class NotificationSessionTarget(val sessionId: String, val serverId: String)

internal fun ServerConfig.notificationServerId(): String = pairedServerId()

class MainActivity : ComponentActivity() {
    internal val openSession = MutableStateFlow<NotificationSessionTarget?>(null)
    val pairRequest = MutableStateFlow<ServerConfig?>(null)
    private var pairingScanAt: Long? = null

    internal fun startPairingScan(): Boolean {
        pairingScanAt = SystemClock.elapsedRealtime()
        return openQrReader(this).also { if (!it) pairingScanAt = null }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        enableEdgeToEdge()
        super.onCreate(savedInstanceState)
        handleIntent(intent)
        setContent {
            RemoteCodeTheme {
                AppNav(activity = this)
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handleIntent(intent)
    }

    override fun onStart() {
        super.onStart()
        val repo = (application as RemoteCodeApp).repository
        lifecycleScope.launch {
            val s = repo.settings.filterNotNull().first()
            if (s.server != null && s.backgroundNotify) ConnectionService.start(this@MainActivity)
        }
    }

    /** 同じリンクの再提示を防ぐ。 */
    private var offeredClip: String? = null

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (!hasFocus || pairRequest.value != null) return
        val cfg = clipboardPairing(this) { link ->
            (link != offeredClip).also { if (it) offeredClip = link }
        } ?: return
        val cur = (application as RemoteCodeApp).repository.settings.value?.server
        val same = cur != null && cur.token == cfg.token && (cur.url == cfg.url || cur.publicUrl == cfg.url)
        if (!same) pairRequest.value = cfg
    }

    private fun handleIntent(intent: Intent?) {
        intent ?: return
        val sessionId = intent.getStringExtra(EXTRA_SESSION)
        val serverId = intent.getStringExtra(EXTRA_NOTIFICATION_SERVER)
        if (sessionId != null && serverId != null) openSession.value = NotificationSessionTarget(sessionId, serverId)
        val scanned = pairingScanAt?.let { SystemClock.elapsedRealtime() - it < 180_000 } == true
        parsePairUri(intent.data, includeComposerCredential = scanned)?.let {
            pairingScanAt = null
            pairRequest.value = it
        }
    }

    companion object {
        const val EXTRA_SESSION = "session"
        internal const val EXTRA_NOTIFICATION_SERVER = "notificationServer"

        private val pairLinkPattern = Regex("""remotecode://pair\?[A-Za-z0-9%&=._~+\-]+(?:#[A-Za-z0-9%&=._~+\-]+)?""")

        fun findPairLink(text: String, includeComposerCredential: Boolean = false): String? =
            pairLinkPattern.find(text)?.value?.let { if (includeComposerCredential) it else it.substringBefore('#') }

        internal fun clipboardPairing(
            context: Context, includeComposerCredential: Boolean = false, acceptLink: (String) -> Boolean = { true },
        ): ServerConfig? {
            val text = runCatching {
                val clipboard = context.getSystemService(ClipboardManager::class.java)?.primaryClip
                clipboard?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(context)?.toString()
            }.getOrNull() ?: return null
            val link = findPairLink(text, includeComposerCredential)?.takeIf(acceptLink) ?: return null
            return parsePairUri(Uri.parse(link), includeComposerCredential)
        }

        fun parsePairUri(uri: Uri?, includeComposerCredential: Boolean = false): ServerConfig? {
            if (uri == null || uri.scheme != "remotecode" || uri.host != "pair") return null
            val param = uri::getQueryParameter
            return pairedServer(param("url")?.trim(), param("token")?.trim(), param("name"), param("cfid"), param("cfsecret")) { url ->
                if (includeComposerCredential) uri.encodedFragment?.takeIf { it.startsWith("composerKey=") }
                    ?.let { composerCredential(url, it.removePrefix("composerKey=")) } else null
            }
        }
    }
}
