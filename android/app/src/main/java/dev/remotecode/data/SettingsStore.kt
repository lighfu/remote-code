package dev.remotecode.data

import android.content.Context
import androidx.datastore.preferences.core.MutablePreferences
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.floatPreferencesKey
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.map

private val Context.dataStore by preferencesDataStore(name = "settings")

const val DEFAULT_BODY_FONT = "Noto Serif JP"
const val DEFAULT_CODE_FONT = "JetBrains Mono"

data class AppSettings(
    val server: ServerConfig?,
    val backgroundNotify: Boolean,
    val lastProvider: String,
    val lastCwd: String,
    /** full / summary / off */
    val thinking: String = "full",
    val toolDetail: Boolean = true,
    val appearance: Appearance = Appearance(),
    val footerDisplay: ChatFooterDisplay = ChatFooterDisplay(),
    val codeWrap: Boolean = true,
    val desktop: DesktopPreferences = DesktopPreferences(),
    val toolWrap: ToolWrapPreferences = ToolWrapPreferences(),
    val localCurrency: String? = null,
    val showBackgroundCommands: Boolean = false,
    val savedServers: List<ServerConfig> = listOfNotNull(server),
)

data class ToolWrapPreferences(val input: Boolean = true, val output: Boolean = false)

enum class DesktopResolution(val wire: String) {
    Standard("normal"), High("high"), Native("native");

    companion object {
        fun restore(value: String?, highDetail: Boolean?) =
            entries.find { it.wire == value } ?: highDetail?.let { if (it) High else Standard }
    }
}

sealed interface DesktopCompression {
    data class Jpeg(val quality: Int) : DesktopCompression

    enum class Png(val wire: String) : DesktopCompression {
        None("none"), Speed("speed"), Balanced("balanced"), Best("best"),
    }
}

data class DesktopPreferences(
    val fps: Int = 30,
    val resolution: DesktopResolution = DesktopResolution.Native,
    val debugOverlay: Boolean = false,
    val capture: String = "auto",
    val codec: String = "jpeg",
    val touchpad: Boolean = true,
    val pointerSpeed: Float = 1f,
    val control: Boolean = true,
    val clipboard: Boolean = true,
    val bitrateMbps: Int = 0,
    val graphMask: Int = 7,
    val manualBitrateMbps: Int = 32,
    val decodeColor: DesktopDecodeColor = DesktopDecodeColor.Auto,
    val decodeLatest: Boolean = true,
    val pixelated: Boolean = true,
    val fixedJpegQuality: Boolean = false,
    val jpegQuality: Int = defaultJpegQuality,
    val pngCompression: DesktopCompression.Png? = null,
    val audio: Boolean = true,
) {
    fun compressionFor(codec: String, supported: Boolean): DesktopCompression? = when {
        !supported -> null
        codec == "png" -> pngCompression
        codec == "jpeg" && fixedJpegQuality -> DesktopCompression.Jpeg(jpegQuality)
        else -> null
    }

    companion object {
        const val defaultJpegQuality = 85
        val jpegQualities = 1..100
        val frameRates = 1..60
        val manualBitrates = 1..150
        val pointerSpeeds = listOf(0.5f, 1f, 1.5f, 2f)
    }
}

data class Appearance(
    /** system / light / dark */
    val themeMode: String = "system",
    val dynamicColor: Boolean = true,
    /** dynamicColor 無効時の色。 */
    val accent: String = "violet",
    val amoled: Boolean = false,
    /** Google Fonts 名。空ならシステム標準。 */
    val bodyFont: String = DEFAULT_BODY_FONT,
    /** 空ならシステムの等幅。 */
    val codeFont: String = DEFAULT_CODE_FONT,
    val textScale: Float = 1f,
    val codeScale: Float = 1f,
    val uiFont: String = "",
)

class SettingsStore(private val context: Context) {
    private object Keys {
        val url = stringPreferencesKey("server_url")
        val token = stringPreferencesKey("server_token")
        val name = stringPreferencesKey("server_name")
        val accessId = stringPreferencesKey("cf_access_id")
        val accessSecret = stringPreferencesKey("cf_access_secret")
        val publicUrl = stringPreferencesKey("public_url")
        val composerKey = stringPreferencesKey("server_composer_key")
        val composerUrl = stringPreferencesKey("server_composer_url")
        val inactiveServers = stringPreferencesKey("inactive_servers")
        val backgroundNotify = booleanPreferencesKey("background_notify")
        val lastProvider = stringPreferencesKey("last_provider")
        val lastCwd = stringPreferencesKey("last_cwd")
        val thinking = stringPreferencesKey("thinking_mode")
        val toolDetail = booleanPreferencesKey("tool_detail")
        val showBackgroundCommands = booleanPreferencesKey("show_background_commands")
        val codeWrap = booleanPreferencesKey("code_wrap")
        val toolInputWrap = booleanPreferencesKey("tool_input_wrap")
        val toolOutputWrap = booleanPreferencesKey("tool_output_wrap")
        val footerContext = booleanPreferencesKey("chat_footer_context")
        val footerCache = booleanPreferencesKey("chat_footer_cache")
        val footerUsage = booleanPreferencesKey("chat_footer_usage")
        val footerStats = booleanPreferencesKey("chat_footer_stats")
        val footerGit = booleanPreferencesKey("chat_footer_git")
        val footerOrder = stringPreferencesKey("chat_footer_order")
        val footerInputTokens = booleanPreferencesKey("chat_footer_input_tokens")
        val footerOutputTokens = booleanPreferencesKey("chat_footer_output_tokens")
        val footerCachedTokens = booleanPreferencesKey("chat_footer_cached_tokens")
        val footerCacheRate = booleanPreferencesKey("chat_footer_cache_rate")
        val footerCostUsd = booleanPreferencesKey("chat_footer_cost_usd")
        val footerCostLocal = booleanPreferencesKey("chat_footer_cost_local")
        val localCurrency = stringPreferencesKey("local_currency")
        val themeMode = stringPreferencesKey("theme_mode")
        val dynamicColor = booleanPreferencesKey("dynamic_color")
        val accent = stringPreferencesKey("accent")
        val amoled = booleanPreferencesKey("amoled")
        val uiFont = stringPreferencesKey("ui_font")
        val bodyFont = stringPreferencesKey("body_font")
        val codeFont = stringPreferencesKey("code_font")
        val textScale = floatPreferencesKey("text_scale")
        val codeScale = floatPreferencesKey("code_scale")
        val desktopFps = intPreferencesKey("desktop_fps")
        val desktopHighDetail = booleanPreferencesKey("desktop_high_detail")
        val desktopResolution = stringPreferencesKey("desktop_resolution")
        val desktopDebugOverlay = booleanPreferencesKey("desktop_debug_overlay")
        val desktopBitrateMbps = intPreferencesKey("desktop_bitrate_mbps")
        val desktopManualBitrateMbps = intPreferencesKey("desktop_manual_bitrate_mbps")
        val desktopDecodeColor = stringPreferencesKey("desktop_decode_color")
        val desktopDecodeLatest = booleanPreferencesKey("desktop_decode_latest")
        val desktopPixelated = booleanPreferencesKey("desktop_pixelated")
        val desktopGraphMask = intPreferencesKey("desktop_graph_mask")
        val desktopCapture = stringPreferencesKey("desktop_capture")
        val desktopCodec = stringPreferencesKey("desktop_codec")
        val desktopFixedJpegQuality = booleanPreferencesKey("desktop_fixed_jpeg_quality")
        val desktopJpegQuality = intPreferencesKey("desktop_jpeg_quality")
        val desktopPngCompression = stringPreferencesKey("desktop_png_compression")
        val desktopTouchpad = booleanPreferencesKey("desktop_touchpad")
        val desktopPointerSpeed = floatPreferencesKey("desktop_pointer_speed")
        val desktopControl = booleanPreferencesKey("desktop_control")
        val desktopClipboard = booleanPreferencesKey("desktop_clipboard")
        val desktopAudio = booleanPreferencesKey("desktop_audio")
    }

    internal companion object {
        private val defaults = DesktopPreferences()

        fun readPairedServers(p: Preferences): PairedServers {
            val url = p[Keys.url]
            val token = p[Keys.token]
            val active = if (!url.isNullOrBlank() && !token.isNullOrBlank()) {
                ServerConfig(url, token, p[Keys.name].orEmpty(), p[Keys.accessId].orEmpty(), p[Keys.accessSecret].orEmpty(), p[Keys.publicUrl].orEmpty(),
                    composerCredential(p[Keys.composerUrl].orEmpty(), p[Keys.composerKey].orEmpty()))
            } else null
            return PairedServers.restore(active, p[Keys.inactiveServers])
        }

        fun writePairedServers(p: MutablePreferences, servers: PairedServers) {
            val active = servers.active
            if (active?.token != p[Keys.token]) {
                p.remove(Keys.desktopClipboard)
                p.remove(Keys.desktopAudio)
                p.remove(Keys.lastCwd)
            }
            if (active != null) {
                p[Keys.url] = active.url
                p[Keys.token] = active.token
                p[Keys.name] = active.name
                p[Keys.accessId] = active.accessId
                p[Keys.accessSecret] = active.accessSecret
                p[Keys.publicUrl] = active.publicUrl
            } else {
                p.remove(Keys.url)
                p.remove(Keys.token)
                p.remove(Keys.name)
                p.remove(Keys.accessId)
                p.remove(Keys.accessSecret)
                p.remove(Keys.publicUrl)
            }
            val composer = active?.composerCredential
            if (composer != null) {
                p[Keys.composerKey] = composer.key
                p[Keys.composerUrl] = composer.url
            } else {
                p.remove(Keys.composerKey)
                p.remove(Keys.composerUrl)
            }
            if (servers.inactive.isEmpty()) p.remove(Keys.inactiveServers)
            else p[Keys.inactiveServers] = servers.encodeInactive()
        }

        fun readDesktopPreferences(p: Preferences) = DesktopPreferences(
            fps = p[Keys.desktopFps]?.takeIf { it in DesktopPreferences.frameRates } ?: defaults.fps,
            resolution = DesktopResolution.restore(p[Keys.desktopResolution], p[Keys.desktopHighDetail]) ?: defaults.resolution,
            debugOverlay = p[Keys.desktopDebugOverlay] ?: defaults.debugOverlay,
            bitrateMbps = p[Keys.desktopBitrateMbps]?.takeIf { it in -1..DesktopPreferences.manualBitrates.last } ?: defaults.bitrateMbps,
            manualBitrateMbps = (p[Keys.desktopManualBitrateMbps] ?: p[Keys.desktopBitrateMbps])
                ?.takeIf { it in DesktopPreferences.manualBitrates } ?: defaults.manualBitrateMbps,
            decodeColor = DesktopDecodeColor.entries.find { it.name.equals(p[Keys.desktopDecodeColor], ignoreCase = true) } ?: defaults.decodeColor,
            decodeLatest = p[Keys.desktopDecodeLatest] ?: defaults.decodeLatest,
            pixelated = p[Keys.desktopPixelated] ?: defaults.pixelated,
            graphMask = p[Keys.desktopGraphMask]?.and(7) ?: defaults.graphMask,
            capture = p[Keys.desktopCapture] ?: defaults.capture,
            codec = p[Keys.desktopCodec] ?: defaults.codec,
            fixedJpegQuality = p[Keys.desktopFixedJpegQuality] ?: defaults.fixedJpegQuality,
            jpegQuality = p[Keys.desktopJpegQuality]?.takeIf { it in DesktopPreferences.jpegQualities }
                ?: defaults.jpegQuality,
            pngCompression = DesktopCompression.Png.entries.find { it.wire == p[Keys.desktopPngCompression] },
            touchpad = p[Keys.desktopTouchpad] ?: defaults.touchpad,
            pointerSpeed = p[Keys.desktopPointerSpeed]?.takeIf { it in DesktopPreferences.pointerSpeeds } ?: defaults.pointerSpeed,
            control = p[Keys.desktopControl] ?: defaults.control,
            clipboard = p[Keys.desktopClipboard] ?: defaults.clipboard,
            audio = p[Keys.desktopAudio] ?: defaults.audio,
        )
    }

    val settings: Flow<AppSettings> = context.dataStore.data.map { p ->
        val servers = readPairedServers(p)
        AppSettings(
            server = servers.active,
            savedServers = servers.all,
            backgroundNotify = p[Keys.backgroundNotify] ?: true,
            lastProvider = p[Keys.lastProvider] ?: Providers.CLAUDE,
            lastCwd = p[Keys.lastCwd] ?: "",
            thinking = p[Keys.thinking] ?: "full",
            toolDetail = p[Keys.toolDetail] ?: true,
            showBackgroundCommands = p[Keys.showBackgroundCommands] ?: false,
            codeWrap = p[Keys.codeWrap] ?: true,
            localCurrency = p[Keys.localCurrency]?.takeIf(::isMonetaryCurrency),
            toolWrap = ToolWrapPreferences(
                input = p[Keys.toolInputWrap] ?: true,
                output = p[Keys.toolOutputWrap] ?: false,
            ),
            desktop = readDesktopPreferences(p),
            footerDisplay = ChatFooterDisplay(
                context = p[Keys.footerContext] ?: true,
                cache = p[Keys.footerCache] ?: true,
                usage = p[Keys.footerUsage] ?: true,
                stats = p[Keys.footerStats] ?: true,
                git = p[Keys.footerGit] ?: true,
                order = p[Keys.footerOrder]?.split(',') ?: ChatFooterItem.entries.map { it.id },
                inputTokens = p[Keys.footerInputTokens] ?: true,
                outputTokens = p[Keys.footerOutputTokens] ?: true,
                cachedTokens = p[Keys.footerCachedTokens] ?: true,
                cacheRate = p[Keys.footerCacheRate] ?: true,
                costUsd = p[Keys.footerCostUsd] ?: true,
                costLocal = p[Keys.footerCostLocal] ?: true,
            ),
            appearance = Appearance(
                themeMode = p[Keys.themeMode] ?: "system",
                dynamicColor = p[Keys.dynamicColor] ?: true,
                accent = p[Keys.accent] ?: "violet",
                amoled = p[Keys.amoled] ?: false,
                uiFont = p[Keys.uiFont] ?: "",
                // 空文字は利用者によるシステム標準の選択。
                bodyFont = p[Keys.bodyFont] ?: DEFAULT_BODY_FONT,
                codeFont = p[Keys.codeFont] ?: DEFAULT_CODE_FONT,
                textScale = p[Keys.textScale] ?: 1f,
                codeScale = p[Keys.codeScale] ?: 1f,
            ),
        )
    }

    private suspend fun <T> set(key: Preferences.Key<T>, value: T?) {
        context.dataStore.edit { prefs ->
            if (value == null) prefs.remove(key) else prefs[key] = value
        }
    }

    suspend fun savePublicUrl(expectedToken: String, url: String) {
        context.dataStore.edit { prefs ->
            if (prefs[Keys.token] == expectedToken) prefs[Keys.publicUrl] = url
        }
    }

    suspend fun mergePair(incoming: ServerConfig) {
        updatePairedServers { it.pair(incoming) }
    }

    suspend fun refreshActivePair(incoming: ServerConfig): Boolean = updatePairedServers { paired ->
        paired.takeIf { it.active?.token == incoming.token }?.pair(incoming)
    }

    suspend fun selectServer(token: String): Boolean = updatePairedServers { it.select(token) }

    suspend fun forgetServer(token: String): Boolean = updatePairedServers { it.forget(token) }

    private suspend fun updatePairedServers(transform: (PairedServers) -> PairedServers?): Boolean {
        var found = false
        context.dataStore.edit { prefs ->
            val updated = transform(readPairedServers(prefs)) ?: return@edit
            writePairedServers(prefs, updated)
            found = true
        }
        return found
    }

    suspend fun setThinking(mode: String) = set(Keys.thinking, mode)

    suspend fun setLocalCurrency(code: String?) {
        require(code == null || isMonetaryCurrency(code))
        set(Keys.localCurrency, code)
    }

    suspend fun setAppearance(a: Appearance) {
        context.dataStore.edit {
            it[Keys.themeMode] = a.themeMode
            it[Keys.dynamicColor] = a.dynamicColor
            it[Keys.accent] = a.accent
            it[Keys.amoled] = a.amoled
            it[Keys.uiFont] = a.uiFont
            it[Keys.bodyFont] = a.bodyFont
            it[Keys.codeFont] = a.codeFont
            it[Keys.textScale] = a.textScale
            it[Keys.codeScale] = a.codeScale
        }
    }

    suspend fun setToolDetail(on: Boolean) = set(Keys.toolDetail, on)

    suspend fun setShowBackgroundCommands(on: Boolean) = set(Keys.showBackgroundCommands, on)

    suspend fun setCodeWrap(on: Boolean) = set(Keys.codeWrap, on)

    suspend fun setToolInputWrap(on: Boolean) = set(Keys.toolInputWrap, on)

    suspend fun setToolOutputWrap(on: Boolean) = set(Keys.toolOutputWrap, on)

    suspend fun setDesktop(prefs: DesktopPreferences, pairedToken: String?) {
        context.dataStore.edit {
            it[Keys.desktopFps] = prefs.fps
            it[Keys.desktopResolution] = prefs.resolution.wire
            it[Keys.desktopDebugOverlay] = prefs.debugOverlay
            it[Keys.desktopBitrateMbps] = prefs.bitrateMbps
            it[Keys.desktopManualBitrateMbps] = prefs.manualBitrateMbps
            it[Keys.desktopDecodeColor] = prefs.decodeColor.name.lowercase()
            it[Keys.desktopDecodeLatest] = prefs.decodeLatest
            it[Keys.desktopPixelated] = prefs.pixelated
            it[Keys.desktopGraphMask] = prefs.graphMask
            it[Keys.desktopCapture] = prefs.capture
            it[Keys.desktopCodec] = prefs.codec
            it[Keys.desktopFixedJpegQuality] = prefs.fixedJpegQuality
            it[Keys.desktopJpegQuality] = prefs.jpegQuality
            if (prefs.pngCompression == null) it.remove(Keys.desktopPngCompression)
            else it[Keys.desktopPngCompression] = prefs.pngCompression.wire
            it[Keys.desktopTouchpad] = prefs.touchpad
            it[Keys.desktopPointerSpeed] = prefs.pointerSpeed
            it[Keys.desktopControl] = prefs.control
            if (pairedToken != null && it[Keys.token] == pairedToken) {
                it[Keys.desktopClipboard] = prefs.clipboard
                it[Keys.desktopAudio] = prefs.audio
            }
        }
    }

    suspend fun setFooterDisplay(display: ChatFooterDisplay) {
        context.dataStore.edit {
            it[Keys.footerContext] = display.context
            it[Keys.footerCache] = display.cache
            it[Keys.footerUsage] = display.usage
            it[Keys.footerStats] = display.stats
            it[Keys.footerGit] = display.git
            it[Keys.footerOrder] = display.orderedItems.joinToString(",") { item -> item.id }
            it[Keys.footerInputTokens] = display.inputTokens
            it[Keys.footerOutputTokens] = display.outputTokens
            it[Keys.footerCachedTokens] = display.cachedTokens
            it[Keys.footerCacheRate] = display.cacheRate
            it[Keys.footerCostUsd] = display.costUsd
            it[Keys.footerCostLocal] = display.costLocal
        }
    }

    suspend fun setBackgroundNotify(on: Boolean) = set(Keys.backgroundNotify, on)

    suspend fun rememberNewSession(provider: String, cwd: String) {
        context.dataStore.edit {
            it[Keys.lastProvider] = provider
            it[Keys.lastCwd] = cwd
        }
    }
}
