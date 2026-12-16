package dev.remotecode.data

import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.mutablePreferencesOf
import androidx.datastore.preferences.core.preferencesOf
import androidx.datastore.preferences.core.stringPreferencesKey
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class DesktopPreferencesTest {
    @Test fun emptyStoreUsesTheViewerDefaults() {
        val expected = DesktopPreferences(
            fps = 30, resolution = DesktopResolution.Native, clipboard = true, audio = true,
            pixelated = true, debugOverlay = false, graphMask = 7, decodeLatest = true,
            bitrateMbps = 0, capture = "auto", codec = "jpeg", fixedJpegQuality = false,
            decodeColor = DesktopDecodeColor.Auto, control = true, touchpad = true, pointerSpeed = 1f,
        )
        assertEquals(expected, DesktopPreferences())
        assertEquals(expected, SettingsStore.readDesktopPreferences(emptyPreferences()))
    }

    @Test fun savedChoicesAndLegacyResolutionOverrideNewDefaults() {
        val highDetail = booleanPreferencesKey("desktop_high_detail")
        val resolution = stringPreferencesKey("desktop_resolution")
        val saved = preferencesOf(
            intPreferencesKey("desktop_fps") to 10, highDetail to false,
            booleanPreferencesKey("desktop_clipboard") to false, booleanPreferencesKey("desktop_audio") to false,
            booleanPreferencesKey("desktop_pixelated") to false, intPreferencesKey("desktop_graph_mask") to 3,
        )
        assertEquals(
            DesktopPreferences(fps = 10, resolution = DesktopResolution.Standard, clipboard = false,
                audio = false, pixelated = false, graphMask = 3),
            SettingsStore.readDesktopPreferences(saved),
        )
        assertEquals(DesktopResolution.High, SettingsStore.readDesktopPreferences(preferencesOf(highDetail to true)).resolution)
        assertEquals(DesktopResolution.Standard,
            SettingsStore.readDesktopPreferences(preferencesOf(resolution to "normal", highDetail to true)).resolution)
    }

    @Test fun writingDesktopPreferencesPreservesTheStoredPairedServerScope() {
        val pngCompression = stringPreferencesKey("desktop_png_compression")
        val stored = mutablePreferencesOf(
            stringPreferencesKey("server_token") to "active",
            booleanPreferencesKey("desktop_clipboard") to false,
            booleanPreferencesKey("desktop_audio") to false,
            pngCompression to "best",
        )
        val changed = DesktopPreferences(
            fps = 48, resolution = DesktopResolution.High, debugOverlay = true, capture = "dxgi", codec = "png",
            touchpad = false, pointerSpeed = 2f, doublePointerSpeed = true, pointerGlide = true, control = false,
            bitrateMbps = 55, graphMask = 3, manualBitrateMbps = 91,
            decodeColor = DesktopDecodeColor.Compact, decodeLatest = false, pixelated = false, fixedJpegQuality = true, jpegQuality = 77,
        )
        SettingsStore.writeDesktopPreferences(stored, changed, "previous")
        assertEquals(changed.copy(clipboard = false, audio = false), SettingsStore.readDesktopPreferences(stored))
        assertNull(stored[pngCompression])

        SettingsStore.writeDesktopPreferences(stored, changed, "active")
        assertEquals(changed, SettingsStore.readDesktopPreferences(stored))
    }

    @Test fun unpairedWritesLeaveMissingPerServerSettingsMissing() {
        val clipboard = booleanPreferencesKey("desktop_clipboard")
        val audio = booleanPreferencesKey("desktop_audio")
        val stored = mutablePreferencesOf(clipboard to false)
        val changed = DesktopPreferences(fps = 15, clipboard = true, audio = false)
        SettingsStore.writeDesktopPreferences(stored, changed, pairedToken = null)

        assertEquals(false, stored[clipboard])
        assertNull(stored[audio])
        assertEquals(changed.copy(clipboard = false, audio = true), SettingsStore.readDesktopPreferences(stored))
    }
}
