package dev.remotecode.ui.settings

import dev.remotecode.ui.common.BackScaffold
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.R
import dev.remotecode.ui.common.SettingsSegment
import dev.remotecode.ui.common.TextButtonDialog
import dev.remotecode.ui.common.ConnectedToggleGroup

import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import android.os.Build
import androidx.annotation.StringRes
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.DarkMode
import androidx.compose.material.icons.rounded.LightMode
import androidx.compose.material.icons.rounded.PhoneAndroid
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialShapes
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Slider
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.toShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.MutableFloatState
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.Appearance
import dev.remotecode.ui.theme.Accents
import dev.remotecode.ui.theme.BodyFonts
import dev.remotecode.ui.theme.CodeFonts
import dev.remotecode.ui.theme.googleFontFamily
import kotlinx.coroutines.launch

private enum class FontTarget(
    @StringRes val title: Int,
    @StringRes val sample: Int,
    val selected: (Appearance) -> String,
    val update: (Appearance, String) -> Appearance,
) {
    UI(R.string.screen_appearance_ui_font, R.string.screen_appearance_ui_sample, Appearance::uiFont, { a, font -> a.copy(uiFont = font) }),
    BODY(R.string.screen_appearance_018, R.string.screen_appearance_020, Appearance::bodyFont, { a, font -> a.copy(bodyFont = font) }),
    CODE(R.string.screen_appearance_021, R.string.screen_appearance_022, Appearance::codeFont, { a, font -> a.copy(codeFont = font) });

    val fonts get() = if (this == CODE) CodeFonts else BodyFonts
    val fallback get() = if (this == CODE) FontFamily.Monospace else FontFamily.Default
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun AppearanceScreen(onBack: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val settings by repo.settings.collectAsState()
    val a = settings?.appearance ?: Appearance()
    val scope = rememberCoroutineScope()
    fun save(next: Appearance) = scope.launch { repo.settingsStore.setAppearance(next) }
    // ドラッグ中は表示だけ変え、離したときに保存する。
    val textScale = remember(a.textScale) { mutableFloatStateOf(a.textScale) }
    val codeScale = remember(a.codeScale) { mutableFloatStateOf(a.codeScale) }
    var fontTarget by rememberSaveable { mutableStateOf<FontTarget?>(null) }
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    val headingPadding = Modifier.padding(start = 4.dp, top = 8.dp)

    BackScaffold(R.string.screen_appearance_001, onBack, R.string.screen_appearance_002) { pad ->
        Column(
            Modifier.padding(pad).fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = 16.dp).padding(bottom = 32.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            SettingsHeading(appString(R.string.screen_appearance_003), headingPadding)
            val modes = listOf(
                Triple("system", appString(R.string.screen_appearance_004), Icons.Rounded.PhoneAndroid),
                Triple("light", appString(R.string.screen_appearance_005), Icons.Rounded.LightMode),
                Triple("dark", appString(R.string.screen_appearance_006), Icons.Rounded.DarkMode),
            )
            ConnectedToggleGroup(modes, selected = { a.themeMode == it.first }, onSelect = { (id) ->
                haptics.tick()
                save(a.copy(themeMode = id))
            }) { (_, label, icon) ->
                ButtonIconLabel(icon, label, spacing = ButtonDefaults.IconSpacing, maxLines = 1, overflow = TextOverflow.Ellipsis)
            }
            SwitchRow(appString(R.string.screen_appearance_007), appString(R.string.screen_appearance_008), a.amoled) { save(a.copy(amoled = it)) }

            SettingsHeading(appString(R.string.screen_appearance_009), headingPadding)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                SwitchRow(appString(R.string.screen_appearance_010), appString(R.string.screen_appearance_011), a.dynamicColor) { save(a.copy(dynamicColor = it)) }
            }
            FlowRow(horizontalArrangement = Arrangement.spacedBy(14.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
                Accents.forEach { acc ->
                    val selected = !a.dynamicColor && a.accent == acc.id
                    Column(horizontalAlignment = Alignment.CenterHorizontally, modifier = Modifier.clickable { haptics.tick(); save(a.copy(accent = acc.id, dynamicColor = false)) }) {
                        Box(
                            Modifier
                                .size(52.dp)
                                .clip(MaterialShapes.Cookie9Sided.toShape())
                                .background(Color(acc.light[0]))
                                .then(if (selected) Modifier.border(3.dp, MaterialTheme.colorScheme.onSurface, MaterialShapes.Cookie9Sided.toShape()) else Modifier),
                            contentAlignment = Alignment.Center,
                        ) {
                            Box(Modifier.size(22.dp).clip(MaterialShapes.Circle.toShape()).background(Color(acc.light[2])))
                            if (selected) Icon(Icons.Rounded.Check, null, tint = Color.White)
                        }
                        Text(acc.label, style = MaterialTheme.typography.labelSmall)
                    }
                }
            }

            SettingsHeading(appString(R.string.screen_appearance_012), headingPadding)
            Card(colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer)) {
                Column(Modifier.padding(16.dp)) {
                    ScaleSlider(R.string.screen_appearance_013, textScale, 0.8f..1.4f, 11) { save(a.copy(textScale = it)) }
                    Text(stringResource(R.string.screen_appearance_014), fontSize = 16.sp * textScale.floatValue, fontFamily = if (a.bodyFont.isBlank()) FontFamily.Default else googleFontFamily(a.bodyFont, FontFamily.Default))
                    Spacer(Modifier.size(14.dp))
                    ScaleSlider(R.string.screen_appearance_015, codeScale, 0.7f..1.5f, 15) { save(a.copy(codeScale = it)) }
                    Box(Modifier.fillMaxWidth().clip(RoundedCornerShape(10.dp)).background(MaterialTheme.colorScheme.surfaceContainerHighest).padding(10.dp)) {
                        Text(stringResource(R.string.screen_appearance_016), fontSize = 12.sp * codeScale.floatValue, fontFamily = googleFontFamily(a.codeFont, FontFamily.Monospace))
                    }
                    TextButton(onClick = {
                        textScale.floatValue = 1f
                        codeScale.floatValue = 1f
                        save(a.copy(textScale = 1f, codeScale = 1f))
                    }) { Text(stringResource(R.string.screen_appearance_017)) }
                }
            }

            SettingsHeading(stringResource(R.string.screen_appearance_fonts), headingPadding)
            FontTarget.entries.forEach { target ->
                val selected = target.selected(a)
                val label = target.fonts.firstOrNull { it.first == selected }?.second ?: selected
                AppearanceRow(stringResource(target.title), label, onClick = { fontTarget = target }) {
                    Icon(Icons.Rounded.ExpandMore, null)
                }
            }
        }
    }
    fontTarget?.let { target ->
        FontPickerDialog(target, target.selected(a), onDismiss = { fontTarget = null }) { font ->
            save(target.update(a, font))
            fontTarget = null
        }
    }
}

@Composable
private fun ScaleSlider(
    @StringRes title: Int, scale: MutableFloatState, range: ClosedFloatingPointRange<Float>, steps: Int,
    onApply: (Float) -> Unit,
) {
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    Row(verticalAlignment = Alignment.CenterVertically) {
        Text(stringResource(title), style = MaterialTheme.typography.titleSmall, modifier = Modifier.weight(1f))
        Text("${(scale.floatValue * 100).toInt()}%", color = MaterialTheme.colorScheme.primary)
    }
    Slider(
        value = scale.floatValue,
        onValueChange = {
            if (Math.round(scale.floatValue / 0.05f) != Math.round(it / 0.05f)) haptics.fineTick()
            scale.floatValue = it
        },
        onValueChangeFinished = { haptics.edge(); onApply(scale.floatValue) },
        valueRange = range,
        steps = steps,
    )
}

@Composable
private fun SwitchRow(title: String, sub: String, checked: Boolean, onChange: (Boolean) -> Unit) {
    AppearanceRow(title, sub, onClick = settingsToggle(checked, onChange)) {
        Switch(checked = checked, onCheckedChange = null)
    }
}

@Composable
private fun AppearanceRow(title: String, summary: String, onClick: () -> Unit, trailing: @Composable () -> Unit) {
    ListItem(
        onClick = onClick,
        supportingContent = { Text(summary) },
        trailingContent = trailing,
        colors = ListItemDefaults.colors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        shapes = ListItemDefaults.shapes(shape = RoundedCornerShape(20.dp)),
    ) { Text(title) }
}

@Composable
private fun FontPickerDialog(target: FontTarget, selected: String, onDismiss: () -> Unit, onPick: (String) -> Unit) {
    val haptics = dev.remotecode.ui.common.rememberHaptics()
    val fonts = target.fonts
    val sample = stringResource(target.sample)
    val fallback = target.fallback
    var draft by rememberSaveable(selected) { mutableStateOf(selected) }
    val state = rememberLazyListState(initialFirstVisibleItemIndex = fonts.indexOfFirst { it.first == selected }.coerceAtLeast(0))
    TextButtonDialog(
        onDismiss, stringResource(target.title), confirmLabel = R.string.screen_appearance_apply,
        dismissLabel = R.string.screen_appearance_cancel, onConfirm = { onPick(draft) },
    ) {
        Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(stringResource(R.string.screen_appearance_019), style = MaterialTheme.typography.bodySmall)
            LazyColumn(
                modifier = Modifier.fillMaxWidth().heightIn(max = 420.dp),
                state = state,
                verticalArrangement = Arrangement.spacedBy(ListItemDefaults.SegmentedGap),
            ) {
                itemsIndexed(fonts, key = { _, font -> font.first }) { i, (id, label) ->
                    val family = remember(id, fallback) { googleFontFamily(id, fallback) }
                    SettingsSegment(
                        label, { RadioButton(selected = id == draft, onClick = null) }, i, fonts.size,
                        supporting = { Text(sample, fontFamily = family, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                        prominent = id == draft,
                    ) { haptics.tick(); draft = id }
                }
            }
        }
    }
}
