package dev.remotecode.ui.sessions

import dev.remotecode.R
import dev.remotecode.ui.common.ButtonIconLabel
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.localizedUsageLabel
import dev.remotecode.i18n.localizedUsageNote
import dev.remotecode.i18n.localizedTicketTitle
import androidx.compose.ui.res.stringResource

import androidx.compose.animation.animateContentSize
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.BarChart
import androidx.compose.material.icons.rounded.ConfirmationNumber
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.Savings
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearWavyProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import dev.remotecode.data.ProviderUsage
import dev.remotecode.data.Credits
import dev.remotecode.data.Providers
import dev.remotecode.data.Tickets
import dev.remotecode.data.UsageInfo
import dev.remotecode.data.UsageWindow
import dev.remotecode.ui.common.ProviderBadge
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

internal val UsageWindow.resetTimestamp get() = resetsAt?.takeIf { it > 0 }

internal fun untilText(ms: Long, now: Long = System.currentTimeMillis()): String {
    val minutes = (ms - now) / 60_000
    return when {
        minutes >= 1440 -> appString(R.string.screen_usage_remaining_days, minutes / 1440, (minutes % 1440) / 60)
        minutes >= 60 -> appString(R.string.screen_usage_remaining_hours, minutes / 60, minutes % 60)
        minutes > 0 -> appString(R.string.screen_usage_remaining_minutes, minutes)
        else -> appString(R.string.screen_usage_remaining_soon)
    }
}

fun dateText(ms: Long): String = SimpleDateFormat("M/d H:mm", Locale.JAPAN).format(Date(ms))

internal fun usagePlan(provider: String, usage: ProviderUsage?): String? =
    usage?.plan?.replaceFirstChar { it.uppercase() } ?: localizedUsageNote(provider, usage)

@Composable
fun UsageCards(usage: UsageInfo?, onOpenUsage: () -> Unit, onRefresh: () -> Unit, modifier: Modifier = Modifier) {
    Column(modifier, verticalArrangement = Arrangement.spacedBy(8.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(stringResource(R.string.screen_usage_card_007), style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.primary, modifier = Modifier.weight(1f).padding(start = 8.dp))
            TextButton(onClick = onOpenUsage) {
                ButtonIconLabel(Icons.Rounded.BarChart, stringResource(R.string.usage_dashboard_open), spacing = ButtonDefaults.IconSpacing)
            }
            IconButton(onClick = onRefresh) { Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_usage_card_008), Modifier.size(20.dp)) }
        }
        Providers.all.forEach { provider -> ProviderUsageCard(provider, usage?.of(provider)) }
    }
}

@Composable
private fun ProviderUsageCard(provider: String, u: ProviderUsage?) {
    var open by remember { mutableStateOf(false) }
    Card(
        onClick = { open = !open },
        colors = CardDefaults.cardColors(containerColor = MaterialTheme.colorScheme.surfaceContainer),
        shape = RoundedCornerShape(24.dp),
        modifier = Modifier.fillMaxWidth().animateContentSize(),
    ) {
        Column(Modifier.padding(14.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                ProviderBadge(provider, running = false, waiting = false, size = 32.dp)
                Spacer(Modifier.size(10.dp))
                Text(Providers.label(provider), style = MaterialTheme.typography.titleMedium, fontWeight = FontWeight.SemiBold, modifier = Modifier.weight(1f))
                val plan = usagePlan(provider, u)
                if (plan != null) Text(plan, style = MaterialTheme.typography.labelMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            when {
                u == null -> Text(stringResource(R.string.screen_usage_card_009), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                u.windows.isEmpty() -> Text(u.error ?: appString(R.string.screen_usage_card_010), style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                else -> u.windows.forEach { UsageWindowRow(it) }
            }
            UsageAccountDetails(provider, u, expanded = open)
        }
    }
}

@Composable
internal fun UsageAccountDetails(provider: String, usage: ProviderUsage?, expanded: Boolean) {
    UsageTickets(provider, usage?.tickets, expanded)
    UsageCredits(usage?.credits)
}

@Composable
internal fun UsageTickets(provider: String, tickets: Tickets?, expanded: Boolean = true, detail: Boolean = false) {
    val count = tickets?.available ?: 0
    if (!detail && count <= 0) return
    val typography = MaterialTheme.typography
    val color = MaterialTheme.colorScheme.onSurfaceVariant
    val label = when {
        !detail -> stringResource(R.string.screen_usage_card_011, count)
        tickets == null -> stringResource(R.string.chat_usage_sheet_009)
        count > 0 -> stringResource(R.string.chat_usage_sheet_008, count)
        else -> stringResource(R.string.chat_usage_sheet_007)
    }
    val labelStyle = if (detail) typography.titleSmall.copy(fontWeight = FontWeight.SemiBold) else typography.bodyMedium
    UsageAccountRow(Icons.Rounded.ConfirmationNumber, label, detail, style = labelStyle)
    val itemModifier = Modifier.padding(start = if (detail) 28.dp else 24.dp)
    if (expanded) tickets?.items.orEmpty().forEach { ticket ->
        val title = localizedTicketTitle(provider, ticket)
        val date = ticket.expiresAt?.let(::dateText)
        val text = if (detail) {
            stringResource(R.string.chat_usage_sheet_006, title.ifBlank { appString(R.string.chat_usage_sheet_005) }) +
                (date?.let { stringResource(R.string.chat_usage_sheet_004, it) } ?: "")
        } else "・$title" + (date?.let { appString(R.string.screen_usage_card_012, it) } ?: "")
        Text(text, itemModifier, style = if (detail) typography.bodyMedium else typography.bodySmall, color = color)
    }
    if (detail && provider == "claude" && count > 0) {
        Text(stringResource(R.string.chat_usage_sheet_003), itemModifier, style = typography.bodySmall, color = color)
    }
}

@Composable
private fun UsageAccountRow(
    icon: ImageVector,
    text: String,
    detail: Boolean = false,
    modifier: Modifier = Modifier,
    style: TextStyle = MaterialTheme.typography.bodyMedium,
) {
    Row(modifier, verticalAlignment = Alignment.CenterVertically) {
        Icon(icon, null, Modifier.size(if (detail) 20.dp else 18.dp), tint = MaterialTheme.colorScheme.tertiary)
        Spacer(Modifier.size(if (detail) 8.dp else 6.dp))
        Text(text, style = style)
    }
}

@Composable
internal fun UsageCredits(credits: Credits?, detail: Boolean = false) {
    if (credits == null || !credits.hasCredits && !credits.unlimited) return
    val balance = credits.balance?.let { it.toDoubleOrNull()?.let { amount -> "%,.0f".format(amount) } ?: it } ?: "-"
    val text = when {
        detail && credits.unlimited -> stringResource(R.string.chat_usage_sheet_002)
        detail -> stringResource(R.string.chat_usage_sheet_001, balance)
        credits.unlimited -> appString(R.string.screen_usage_card_013)
        else -> appString(R.string.screen_usage_card_014, balance)
    }
    val modifier = if (detail) Modifier.padding(start = 16.dp) else Modifier
    UsageAccountRow(Icons.Rounded.Savings, text, detail, modifier)
}

@Composable
fun usageColor(usedPercent: Int): Color = when {
    usedPercent >= 90 -> MaterialTheme.colorScheme.error
    usedPercent >= 70 -> MaterialTheme.colorScheme.tertiary
    else -> MaterialTheme.colorScheme.primary
}

fun resetText(w: UsageWindow): String? {
    val at = w.resetTimestamp
    if (at != null) return appString(R.string.screen_usage_card_015, dateText(at)) + untilText(at)
    return w.resetsText?.let { appString(R.string.screen_usage_card_016, it) }
}

@Composable
fun UsageWindowRow(w: UsageWindow) {
    val left = (100 - w.usedPercent).coerceIn(0, 100)
    val color = usageColor(w.usedPercent)
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(localizedUsageLabel(w), style = MaterialTheme.typography.bodyMedium, modifier = Modifier.weight(1f))
            Text(stringResource(R.string.screen_usage_card_017, left), style = MaterialTheme.typography.labelLarge, color = color, fontWeight = FontWeight.SemiBold)
        }
        LinearWavyProgressIndicator(
            progress = { w.usedPercent / 100f },
            color = color,
            trackColor = MaterialTheme.colorScheme.surfaceContainerHighest,
            modifier = Modifier.fillMaxWidth().height(10.dp),
        )
        val reset = resetText(w)
        Text(stringResource(R.string.screen_usage_card_018, w.usedPercent) + (reset?.let { " · $it" } ?: ""), style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}
