package dev.remotecode.data

import androidx.annotation.StringRes
import dev.remotecode.R

enum class DesktopDecodeColor(@StringRes val title: Int) {
    Auto(R.string.desktop_automatic),
    Full(R.string.desktop_decode_full),
    Compact(R.string.desktop_decode_compact);

    internal fun uses32Bit(codec: String, resolution: DesktopResolution): Boolean =
        codec == "png" || this == Full || (this == Auto && resolution != DesktopResolution.Standard)
}
