package dev.remotecode.data

import android.content.Context
import androidx.annotation.StringRes
import androidx.datastore.preferences.core.MutablePreferences
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.floatPreferencesKey
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import dev.remotecode.R
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.map

private val Context.dataStore by preferencesDataStore(name = "settings")

private fun <T> MutablePreferences.setOrRemove(key: Preferences.Key<T>, value: T?) {
    if (value == null) remove(key) else this[key] = value
}

/** Keep the storage key with its writer and, for direct fields, its reader. */
private class PreferenceFields<S : Any> {
    private val writers = mutableListOf<(MutablePreferences, S?) -> Unit>()
    private val readers = mutableListOf<(Preferences, S) -> S>()

    fun <T> bind(key: Preferences.Key<T>, value: (S) -> T?): Preferences.Key<T> {
        writers += { prefs, settings -> prefs.setOrRemove(key, settings?.let(value)) }
        return key
    }

    fun write(prefs: MutablePreferences, settings: S?) = writers.forEach { it(prefs, settings) }

    fun <T> field(key: Preferences.Key<T>, value: (S) -> T?, allowed: (T) -> Boolean = { true }, replace: S.(T) -> S) =
        readField(bind(key, value)) { if (allowed(it)) replace(it) else this }

    fun <T> readField(key: Preferences.Key<T>, replace: S.(T) -> S): Preferences.Key<T> {
        addReader { prefs, settings -> prefs[key]?.let { settings.replace(it) } ?: settings }
        return key
    }

    fun addReader(read: (Preferences, S) -> S) { readers += read }

    fun read(prefs: Preferences, defaults: S): S = readers.fold(defaults) { settings, read -> read(prefs, settings) }
}

const val DEFAULT_BODY_FONT = "Noto Serif JP"
const val DEFAULT_CODE_FONT = "JetBrains Mono"

data class AppSettings(
    val server: ServerConfig?,
    val backgroundNotify: Boolean = true,
    val lastProvider: String = Providers.CLAUDE,
    val lastCwd: String = "",
    /** full / summary / off */
    val thinking: String = ThinkingModes.FULL,
    val toolDetail: Boolean = true,
    val appearance: Appearance = Appearance(),
    val footerDisplay: ChatFooterDisplay = ChatFooterDisplay(),
    val codeWrap: Boolean = true,
    val desktop: DesktopPreferences = DesktopPreferences(),
    val toolWrap: ToolWrapPreferences = ToolWrapPreferences(),
    val localCurrency: String? = null,
    val showBackgroundCommands: Boolean = false,
    val savedServers: List<ServerConfig> = listOfNotNull(server),
    val chatScrollStyle: ChatScrollStyle = ChatScrollStyle.Minimap,
)

data class ToolWrapPreferences(val input: Boolean = true, val output: Boolean = false)

enum class ChatScrollStyle(val id: String, @StringRes val label: Int) {
    Minimap("minimap", R.string.settings_chat_scroll_minimap),
    Classic("classic", R.string.settings_chat_scroll_classic),
}

internal enum class AppSwitchSetting(
    @StringRes val label: Int, name: String, private val read: (AppSettings) -> Boolean, val replace: AppSettings.(Boolean) -> AppSettings,
) {
    Input(R.string.settings_wrap_tool_input, "tool_input_wrap", { it.toolWrap.input }, { copy(toolWrap = toolWrap.copy(input = it)) }),
    Output(R.string.settings_wrap_tool_output, "tool_output_wrap", { it.toolWrap.output }, { copy(toolWrap = toolWrap.copy(output = it)) }),
    Files(R.string.settings_wrap_files_and_diffs, "code_wrap", AppSettings::codeWrap, { copy(codeWrap = it) }),
    ToolDetail(R.string.screen_settings_029, "tool_detail", AppSettings::toolDetail, { copy(toolDetail = it) }),
    BackgroundCommands(R.string.settings_background_commands, "show_background_commands", AppSettings::showBackgroundCommands, { copy(showBackgroundCommands = it) }),
    BackgroundNotify(R.string.screen_settings_021, "background_notify", AppSettings::backgroundNotify, { copy(backgroundNotify = it) });

    val key = booleanPreferencesKey(name)
    fun checked(settings: AppSettings?) = read(settings ?: defaults)

    companion object {
        val wraps = listOf(Input, Output, Files)
        private val defaults = AppSettings(null)
    }
}

enum class DesktopResolution(val wire: String, @StringRes val title: Int, @StringRes val detail: Int) {
    Standard("normal", R.string.desktop_quality_standard, R.string.desktop_dpi_standard),
    High("high", R.string.desktop_quality_high, R.string.desktop_dpi_high),
    Native("native", R.string.desktop_quality_native, R.string.desktop_dpi_native);

    companion object {
        fun restore(value: String?, highDetail: Boolean?) =
            entries.find { it.wire == value } ?: highDetail?.let { if (it) High else Standard }
    }
}

sealed interface DesktopCompression {
    data class Jpeg(val quality: Int) : DesktopCompression

    enum class Png(val wire: String, @StringRes val title: Int) : DesktopCompression {
        None("none", R.string.desktop_png_compression_none),
        Speed("speed", R.string.desktop_png_compression_speed),
        Balanced("balanced", R.string.desktop_png_compression_balanced),
        Best("best", R.string.desktop_png_compression_best),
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
    val doublePointerSpeed: Boolean = false,
    val pointerGlide: Boolean = false,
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
        val activeServer = PreferenceFields<ServerConfig>()
        val url = activeServer.bind(stringPreferencesKey("server_url"), ServerConfig::url)
        val token = activeServer.bind(stringPreferencesKey("server_token"), ServerConfig::token)
        val name = activeServer.bind(stringPreferencesKey("server_name"), ServerConfig::name)
        val accessId = activeServer.bind(stringPreferencesKey("cf_access_id"), ServerConfig::accessId)
        val accessSecret = activeServer.bind(stringPreferencesKey("cf_access_secret"), ServerConfig::accessSecret)
        val publicUrl = activeServer.bind(stringPreferencesKey("public_url"), ServerConfig::publicUrl)
        val composerKey = activeServer.bind(stringPreferencesKey("server_composer_key")) { it.composerCredential?.key }
        val composerUrl = activeServer.bind(stringPreferencesKey("server_composer_url")) { it.composerCredential?.url }
        val inactiveServers = stringPreferencesKey("inactive_servers")
        val app = PreferenceFields<AppSettings>().apply {
            for (setting in AppSwitchSetting.entries) readField(setting.key, setting.replace)
        }
        val lastProvider = app.readField(stringPreferencesKey("last_provider")) { copy(lastProvider = it) }
        val lastCwd = app.readField(stringPreferencesKey("last_cwd")) { copy(lastCwd = it) }
        val thinking = app.readField(stringPreferencesKey("thinking_mode")) { copy(thinking = it) }
        val chatScrollStyle = app.readField(stringPreferencesKey("chat_scroll_style")) { id ->
            ChatScrollStyle.entries.firstOrNull { it.id == id }?.let { copy(chatScrollStyle = it) } ?: this
        }
        val footer = PreferenceFields<ChatFooterDisplay>().apply {
            for (item in ChatFooterItem.entries) field(booleanPreferencesKey("chat_footer_${item.id}"), item.visible, replace = item.withVisibility)
            field(stringPreferencesKey("chat_footer_order"), { it.orderedItems.joinToString(",") { item -> item.id } }) { copy(order = it.split(',')) }
            field(booleanPreferencesKey("chat_footer_input_tokens"), ChatFooterDisplay::inputTokens) { copy(inputTokens = it) }
            field(booleanPreferencesKey("chat_footer_output_tokens"), ChatFooterDisplay::outputTokens) { copy(outputTokens = it) }
            field(booleanPreferencesKey("chat_footer_cached_tokens"), ChatFooterDisplay::cachedTokens) { copy(cachedTokens = it) }
            field(booleanPreferencesKey("chat_footer_cache_rate"), ChatFooterDisplay::cacheRate) { copy(cacheRate = it) }
            field(booleanPreferencesKey("chat_footer_cost_usd"), ChatFooterDisplay::costUsd) { copy(costUsd = it) }
            field(booleanPreferencesKey("chat_footer_cost_local"), ChatFooterDisplay::costLocal) { copy(costLocal = it) }
        }
        val localCurrency = app.readField(stringPreferencesKey("local_currency")) {
            copy(localCurrency = it.takeIf(::isMonetaryCurrency))
        }
        val appearance = PreferenceFields<Appearance>().apply {
            field(stringPreferencesKey("theme_mode"), Appearance::themeMode) { copy(themeMode = it) }
            field(booleanPreferencesKey("dynamic_color"), Appearance::dynamicColor) { copy(dynamicColor = it) }
            field(stringPreferencesKey("accent"), Appearance::accent) { copy(accent = it) }
            field(booleanPreferencesKey("amoled"), Appearance::amoled) { copy(amoled = it) }
            field(stringPreferencesKey("ui_font"), Appearance::uiFont) { copy(uiFont = it) }
            field(stringPreferencesKey("body_font"), Appearance::bodyFont) { copy(bodyFont = it) }
            field(stringPreferencesKey("code_font"), Appearance::codeFont) { copy(codeFont = it) }
            field(floatPreferencesKey("text_scale"), Appearance::textScale) { copy(textScale = it) }
            field(floatPreferencesKey("code_scale"), Appearance::codeScale) { copy(codeScale = it) }
        }
        val desktop = PreferenceFields<DesktopPreferences>().apply {
            field(intPreferencesKey("desktop_fps"), DesktopPreferences::fps, DesktopPreferences.frameRates::contains) { copy(fps = it) }
            field(booleanPreferencesKey("desktop_debug_overlay"), DesktopPreferences::debugOverlay) { copy(debugOverlay = it) }
            field(stringPreferencesKey("desktop_decode_color"), { it.decodeColor.name.lowercase() }) { value ->
                DesktopDecodeColor.entries.find { it.name.equals(value, ignoreCase = true) }?.let { copy(decodeColor = it) } ?: this
            }
            field(booleanPreferencesKey("desktop_decode_latest"), DesktopPreferences::decodeLatest) { copy(decodeLatest = it) }
            field(booleanPreferencesKey("desktop_pixelated"), DesktopPreferences::pixelated) { copy(pixelated = it) }
            field(intPreferencesKey("desktop_graph_mask"), DesktopPreferences::graphMask) { copy(graphMask = it and 7) }
            field(stringPreferencesKey("desktop_capture"), DesktopPreferences::capture) { copy(capture = it) }
            field(stringPreferencesKey("desktop_codec"), DesktopPreferences::codec) { copy(codec = it) }
            field(booleanPreferencesKey("desktop_fixed_jpeg_quality"), DesktopPreferences::fixedJpegQuality) { copy(fixedJpegQuality = it) }
            field(intPreferencesKey("desktop_jpeg_quality"), DesktopPreferences::jpegQuality, DesktopPreferences.jpegQualities::contains) { copy(jpegQuality = it) }
            field(stringPreferencesKey("desktop_png_compression"), { it.pngCompression?.wire }) { value ->
                copy(pngCompression = DesktopCompression.Png.entries.find { it.wire == value })
            }
            field(booleanPreferencesKey("desktop_touchpad"), DesktopPreferences::touchpad) { copy(touchpad = it) }
            field(floatPreferencesKey("desktop_pointer_speed"), DesktopPreferences::pointerSpeed, DesktopPreferences.pointerSpeeds::contains) { copy(pointerSpeed = it) }
            field(booleanPreferencesKey("desktop_double_pointer_speed"), DesktopPreferences::doublePointerSpeed) { copy(doublePointerSpeed = it) }
            field(booleanPreferencesKey("desktop_pointer_glide"), DesktopPreferences::pointerGlide) { copy(pointerGlide = it) }
            field(booleanPreferencesKey("desktop_control"), DesktopPreferences::control) { copy(control = it) }
            val resolution = bind(stringPreferencesKey("desktop_resolution")) { it.resolution.wire }
            val highDetail = booleanPreferencesKey("desktop_high_detail")
            val bitrate = field(intPreferencesKey("desktop_bitrate_mbps"), DesktopPreferences::bitrateMbps, (-1..DesktopPreferences.manualBitrates.last)::contains) { copy(bitrateMbps = it) }
            val manual = bind(intPreferencesKey("desktop_manual_bitrate_mbps"), DesktopPreferences::manualBitrateMbps)
            addReader { prefs, current -> current.copy(
                resolution = DesktopResolution.restore(prefs[resolution], prefs[highDetail]) ?: current.resolution,
                manualBitrateMbps = (prefs[manual] ?: prefs[bitrate])?.takeIf(DesktopPreferences.manualBitrates::contains) ?: current.manualBitrateMbps,
            ) }
        }
        val pairedDesktop = PreferenceFields<DesktopPreferences>().apply {
            field(booleanPreferencesKey("desktop_clipboard"), DesktopPreferences::clipboard) { copy(clipboard = it) }
            field(booleanPreferencesKey("desktop_audio"), DesktopPreferences::audio) { copy(audio = it) }
        }
    }

    internal companion object {
        private val defaults = DesktopPreferences()

        fun readPairedServers(p: Preferences): PairedServers {
            val active = pairedServer(p[Keys.url], p[Keys.token], p[Keys.name], p[Keys.accessId], p[Keys.accessSecret], p[Keys.publicUrl]) {
                composerCredential(p[Keys.composerUrl], p[Keys.composerKey])
            }
            return PairedServers.restore(active, p[Keys.inactiveServers])
        }

        fun writePairedServers(p: MutablePreferences, servers: PairedServers) {
            val active = servers.active
            if (active?.token != p[Keys.token]) {
                Keys.pairedDesktop.write(p, null)
                p.remove(Keys.lastCwd)
            }
            Keys.activeServer.write(p, active)
            p.setOrRemove(Keys.inactiveServers, servers.encodeInactive())
        }

        fun readDesktopPreferences(p: Preferences) = Keys.pairedDesktop.read(p, Keys.desktop.read(p, defaults))

        fun writeDesktopPreferences(p: MutablePreferences, prefs: DesktopPreferences, pairedToken: String?) {
            Keys.desktop.write(p, prefs)
            if (pairedToken != null && p[Keys.token] == pairedToken) Keys.pairedDesktop.write(p, prefs)
        }
    }

    val settings: Flow<AppSettings> = context.dataStore.data.map { p ->
        val servers = readPairedServers(p)
        val settings = AppSettings(
            server = servers.active,
            savedServers = servers.all,
            desktop = readDesktopPreferences(p),
            footerDisplay = Keys.footer.read(p, ChatFooterDisplay()),
            appearance = Keys.appearance.read(p, Appearance()),
        )
        Keys.app.read(p, settings)
    }

    private suspend fun edit(write: MutablePreferences.() -> Unit) { context.dataStore.edit { it.write() } }

    private suspend fun <T> set(key: Preferences.Key<T>, value: T?) = edit { setOrRemove(key, value) }

    suspend fun savePublicUrl(expectedToken: String, url: String) = edit {
        if (this[Keys.token] == expectedToken) this[Keys.publicUrl] = url
    }

    suspend fun mergePair(incoming: ServerConfig, activeOnly: Boolean = false): Boolean = updatePairedServers { paired ->
        paired.takeIf { !activeOnly || it.active?.token == incoming.token }?.pair(incoming)
    }

    suspend fun selectServer(token: String): Boolean = updatePairedServers { it.select(token) }

    suspend fun forgetServer(token: String): Boolean = updatePairedServers { it.forget(token) }

    private suspend fun updatePairedServers(transform: (PairedServers) -> PairedServers?): Boolean {
        var found = false
        edit {
            val updated = transform(readPairedServers(this)) ?: return@edit
            writePairedServers(this, updated)
            found = true
        }
        return found
    }

    suspend fun setThinking(mode: String) = set(Keys.thinking, mode)
    suspend fun setChatScrollStyle(style: ChatScrollStyle) = set(Keys.chatScrollStyle, style.id)

    suspend fun setLocalCurrency(code: String?) {
        require(code == null || isMonetaryCurrency(code))
        set(Keys.localCurrency, code)
    }

    suspend fun setAppearance(a: Appearance) = edit { Keys.appearance.write(this, a) }

    suspend fun setCodeWrap(on: Boolean) = setSwitch(AppSwitchSetting.Files, on)

    internal suspend fun setSwitch(setting: AppSwitchSetting, on: Boolean) = set(setting.key, on)

    suspend fun setDesktop(prefs: DesktopPreferences, pairedToken: String?) = edit { writeDesktopPreferences(this, prefs, pairedToken) }

    suspend fun setFooterDisplay(display: ChatFooterDisplay) = edit { Keys.footer.write(this, display) }

    suspend fun rememberNewSession(provider: String, cwd: String) = edit {
        this[Keys.lastProvider] = provider
        this[Keys.lastCwd] = cwd
    }
}
