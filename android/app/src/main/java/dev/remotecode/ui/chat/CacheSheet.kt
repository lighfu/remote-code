package dev.remotecode.ui.chat

import dev.remotecode.R
import dev.remotecode.i18n.appString
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Bolt
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.CacheRequest
import dev.remotecode.data.CacheSummary
import dev.remotecode.data.SessionDetailField
import dev.remotecode.ui.common.rememberNow
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

private val ReadColor = Color(0xFF2EB67D)
private val WriteColor = Color(0xFFE0A526)
private val UncachedColor = Color(0xFFE5677B)

/** 残り時間（ms）。期限切れは 0 以下。 */
fun cacheRemaining(c: CacheSummary, now: Long): Long = c.lastAt + c.ttlMs - now

private fun CacheSummary?.warmRemaining(now: Long): Long? = this?.let { cacheRemaining(it, now) }?.takeIf { it > 0 }

fun mmss(ms: Long): String {
    val s = (ms.coerceAtLeast(0) / 1000)
    return if (s >= 3600) "%d:%02d:%02d".format(s / 3600, (s % 3600) / 60, s % 60) else "%d:%02d".format(s / 60, s % 60)
}

@Composable
fun CachePill(cache: CacheSummary?, onClick: () -> Unit) {
    val now = rememberNow()
    val left = cache.warmRemaining(now)
    val color = when {
        cache == null -> MaterialTheme.colorScheme.onSurfaceVariant
        left == null -> MaterialTheme.colorScheme.error
        left < 60_000 -> MaterialTheme.colorScheme.tertiary
        else -> ReadColor
    }
    UsagePillFrame(onClick) {
        UsagePillValue(
            label = when {
                cache == null -> stringResource(R.string.chat_cache_sheet_023)
                left != null -> stringResource(R.string.chat_cache_sheet_022) + mmss(left)
                else -> stringResource(R.string.chat_cache_sheet_021)
            },
            color = color,
            progress = if (cache != null && left != null) ({ left.toFloat() / cache.ttlMs }) else null,
        ) { Icon(Icons.Rounded.Bolt, null, Modifier.size(13.dp), tint = color) }
    }
}

@Composable
internal fun UsagePillFrame(onClick: () -> Unit, content: @Composable RowScope.() -> Unit) {
    Surface(onClick = onClick, shape = RoundedCornerShape(50), color = MaterialTheme.colorScheme.surfaceContainerHigh) {
        Row(Modifier.padding(horizontal = 8.dp, vertical = 4.dp), verticalAlignment = Alignment.CenterVertically, content = content)
    }
}

@Composable
internal fun UsagePillValue(
    label: String, color: Color, progress: (() -> Float)? = null, gap: Dp = 5.dp,
    fallback: @Composable () -> Unit = {},
) {
    if (progress != null) UsagePillRing(color, progress = progress) else fallback()
    Spacer(Modifier.size(gap))
    Text(label, style = MaterialTheme.typography.labelSmall, color = color)
}

@Composable
private fun UsagePillRing(
    color: Color, size: Dp = 13.dp, stroke: Dp = 2.dp, trackAlpha: Float = 0.5f, progress: () -> Float,
) {
    CircularProgressIndicator(
        progress = { progress().coerceIn(0f, 1f) },
        color = color,
        trackColor = MaterialTheme.colorScheme.outlineVariant.copy(alpha = trackAlpha),
        strokeWidth = stroke,
        modifier = Modifier.size(size),
    )
}

@Composable
internal fun UsageDetailCard(
    spacing: Dp,
    body: Modifier = Modifier.padding(16.dp),
    shape: Shape = CardDefaults.shape,
    content: @Composable ColumnScope.() -> Unit,
) = Card(colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer), shape = shape) {
    Column(body, verticalArrangement = Arrangement.spacedBy(spacing), content = content)
}

@Composable
fun CacheSheet(sessionId: String, onDismiss: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val meta by repo.meta.collectAsState()
    val money = rememberUsageMoney(meta)
    val state = rememberLiveSessionDetail(sessionId, SessionDetailField.Cache, 5_000) { target ->
        repo.api.cacheDetail(sessionId, expectedServer = target)
    }
    val now = rememberNow()
    LiveDetailSheet(state, R.string.chat_cache_sheet_020, onDismiss) { d ->
        LazyColumn(contentPadding = PaddingValues(start = 20.dp, end = 20.dp, bottom = 32.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            item { LiveCard(d.summary, now) }
            item {
                val t = d.totals
                UsageDetailCard(spacing = 8.dp) {
                    Text(stringResource(R.string.chat_cache_sheet_019, t.requests), style = MaterialTheme.typography.titleSmall)
                    Text(stringResource(R.string.chat_cache_sheet_018).format(t.hitRate * 100), style = MaterialTheme.typography.headlineSmall, fontWeight = FontWeight.SemiBold, color = ReadColor)
                    StackBar(t.read, t.write5m + t.write1h, t.uncached)
                    Legend(appString(R.string.chat_cache_sheet_017), t.read, ReadColor)
                    Legend(appString(R.string.chat_cache_sheet_016, tokensText(t.write1h), tokensText(t.write5m)), t.write5m + t.write1h, WriteColor)
                    Legend(appString(R.string.chat_cache_sheet_015), t.uncached, UncachedColor)
                    Text(
                        stringResource(
                            if (d.savedPartial && d.savedKnown != false && d.savedUsd != null) R.string.chat_cache_savings_partial else R.string.chat_cache_sheet_014,
                            money.format(d.savedUsd.takeUnless { d.savedKnown == false }),
                        ),
                        style = MaterialTheme.typography.bodyMedium,
                    )
                    DetailCaption(stringResource(R.string.chat_cache_sheet_013, d.expiredCount.coerceAtLeast(0)))
                }
            }
            if (d.heatmap?.cells?.isNotEmpty() == true || d.recent.isNotEmpty()) {
                item(key = "cache-heatmap") { CacheHitHeatmap(d) }
            }
            item { Text(stringResource(R.string.chat_cache_sheet_011), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = Modifier.padding(top = 6.dp)) }
            items(d.recent) { q -> RequestRow(q, d.summary?.ttlMs ?: 300_000) }
        }
    }
}

@Composable
private fun LiveCard(s: CacheSummary?, now: Long) {
    val left = s.warmRemaining(now)
    Card(colors = CardDefaults.cardColors(containerColor = if (left != null) ReadColor.copy(alpha = 0.15f) else MaterialTheme.colorScheme.errorContainer)) {
        Row(Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Box(contentAlignment = Alignment.Center) {
                UsagePillRing(ReadColor, size = 72.dp, stroke = 6.dp, trackAlpha = 0.4f) {
                    if (s == null || left == null) 0f else left.toFloat() / s.ttlMs
                }
                Text(if (left != null) mmss(left) else stringResource(R.string.chat_cache_sheet_010), style = MaterialTheme.typography.labelLarge, fontWeight = FontWeight.SemiBold)
            }
            Spacer(Modifier.width(16.dp))
            Column(verticalArrangement = Arrangement.spacedBy(3.dp)) {
                Text(if (left != null) stringResource(R.string.chat_cache_sheet_009) else stringResource(R.string.chat_cache_sheet_008), style = MaterialTheme.typography.titleMedium)
                if (s != null) {
                    Text(stringResource(R.string.chat_cache_sheet_007, if (s.ttlMs >= 3_600_000) appString(R.string.chat_cache_sheet_006) else appString(R.string.chat_cache_sheet_005), clock(s.lastAt)), style = MaterialTheme.typography.bodySmall)
                    Text(stringResource(R.string.chat_cache_sheet_004).format(s.lastHit * 100), style = MaterialTheme.typography.bodySmall)
                    if (left == null) DetailCaption(stringResource(R.string.chat_cache_sheet_003))
                } else {
                    Text(stringResource(R.string.chat_cache_sheet_002), style = MaterialTheme.typography.bodySmall)
                }
            }
        }
    }
}

@Composable
private fun RequestRow(q: CacheRequest, ttlMs: Long) {
    val all = q.read + q.write5m + q.write1h + q.uncached
    val hit = if (all > 0) q.read * 100.0 / all else 0.0
    val expired = q.gapMs != null && q.gapMs > ttlMs && q.read == 0L
    Column(Modifier.fillMaxWidth().padding(vertical = 4.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(clock(q.at), style = MaterialTheme.typography.labelMedium, modifier = Modifier.width(64.dp))
            Text("%.1f%%".format(hit), style = MaterialTheme.typography.labelMedium, fontWeight = FontWeight.SemiBold, color = if (hit >= 80) ReadColor else UncachedColor, modifier = Modifier.width(56.dp))
            Text(
                stringResource(R.string.chat_cache_sheet_001, tokensText(q.read), tokensText(q.write5m + q.write1h), tokensText(q.uncached)),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.weight(1f),
            )
            q.gapMs?.let {
                Text("+" + mmss(it), style = MaterialTheme.typography.labelSmall, color = if (expired) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
        StackBar(q.read, q.write5m + q.write1h, q.uncached, height = 6)
    }
}

@Composable
private fun StackBar(read: Long, write: Long, uncached: Long, height: Int = 12) = TokenBar(
    listOf(read to ReadColor, write to WriteColor, uncached to UncachedColor),
    (read + write + uncached).coerceAtLeast(1),
    Modifier.fillMaxWidth().height(height.dp).clip(RoundedCornerShape(height.dp / 2)).background(MaterialTheme.colorScheme.surfaceContainerHighest),
)

@Composable
internal fun TokenBar(segments: List<Pair<Long, Color>>, total: Long, modifier: Modifier) {
    Row(modifier) {
        segments.forEach { (tokens, color) ->
            val weight = tokens.toFloat() / total
            if (weight > 0f) Box(Modifier.weight(weight).fillMaxHeight().background(color))
        }
    }
}

@Composable
private fun Legend(label: String, tokens: Long, color: Color) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Box(Modifier.size(10.dp).clip(CircleShape).background(color))
        Spacer(Modifier.width(8.dp))
        Text(label, style = MaterialTheme.typography.bodySmall, modifier = Modifier.weight(1f))
        DetailCaption(tokensText(tokens))
    }
}

private fun clock(ms: Long): String = if (ms <= 0) "-" else SimpleDateFormat("H:mm:ss", Locale.JAPAN).format(Date(ms))
