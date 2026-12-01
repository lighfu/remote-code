package dev.remotecode.ui.chat

import dev.remotecode.ui.common.rememberNow

import dev.remotecode.ui.common.AppModalBottomSheet
import dev.remotecode.R
import dev.remotecode.i18n.appString
import dev.remotecode.i18n.localizedUsageLabel
import dev.remotecode.i18n.weekly
import dev.remotecode.i18n.allModels
import dev.remotecode.i18n.displayScope
import androidx.compose.ui.res.stringResource

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.DataUsage
import androidx.compose.material3.Icon
import androidx.compose.material3.LoadingIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ProviderUsage
import dev.remotecode.data.UsageWindow
import dev.remotecode.ui.common.BrandIcon
import dev.remotecode.ui.common.relativeTime
import dev.remotecode.ui.common.rememberUiSubmission
import dev.remotecode.ui.sessions.UsageWindowRow
import dev.remotecode.ui.sessions.UsageCredits
import dev.remotecode.ui.sessions.UsageTickets
import dev.remotecode.ui.sessions.usageColor
import dev.remotecode.ui.sessions.usagePlan

private fun pillWindows(u: ProviderUsage?): List<Pair<String, UsageWindow>> {
    val ws = u?.windows.orEmpty()
    val week = ws.firstOrNull { it.weekly && it.allModels } ?: ws.firstOrNull { it.weekly && it.displayScope == null }
    val (preferred, other) = ws.filter { it.weekly && it.displayScope != null && it != week }
        .partition { it.label.contains("Fable", ignoreCase = true) }
    // 表示枠を絞り、Fable を優先する。
    val byModel = (preferred + other)
        .take(if (week != null) 1 else 2)
        .map { it.displayScope.orEmpty() to it }
    return listOfNotNull(week?.let { appString(R.string.chat_usage_sheet_016) to it }) + byModel
}

@Composable
fun UsagePill(provider: String, onClick: () -> Unit) {
    val usage by RemoteCodeApp.instance.repository.usage.collectAsState()
    val u = usage?.of(provider)
    val shown = pillWindows(u).ifEmpty { u?.windows.orEmpty().take(1).map { localizedUsageLabel(it) to it } }
    UsagePillFrame(onClick) {
        if (shown.isEmpty()) {
            val color = MaterialTheme.colorScheme.onSurfaceVariant
            UsagePillValue(stringResource(R.string.chat_usage_sheet_015), color) {
                Icon(Icons.Rounded.DataUsage, null, Modifier.size(13.dp), tint = color)
            }
        }
        shown.forEachIndexed { i, (name, w) ->
            if (i > 0) Spacer(Modifier.size(8.dp))
            UsagePillValue("$name ${w.usedPercent}%", usageColor(w.usedPercent), progress = { w.usedPercent / 100f }, gap = 4.dp)
        }
    }
}

@Composable
fun UsageSheet(provider: String, onDismiss: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val usage by repo.usage.collectAsState()
    val u = usage?.of(provider)
    val refresh = rememberUiSubmission()
    val now = rememberNow()
    fun reload() = refresh.launch { repo.refreshUsage(force = true) }
    LaunchedEffect(Unit) { if (u == null || now - u.at > 60_000) reload() }

    AppModalBottomSheet(onDismiss) {
        Column(
            Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).navigationBarsPadding().padding(horizontal = 20.dp).padding(bottom = 24.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                BrandIcon(provider, 28.dp)
                Spacer(Modifier.size(10.dp))
                Column(Modifier.weight(1f)) {
                    Text(stringResource(R.string.chat_usage_sheet_014, dev.remotecode.data.Providers.label(provider)), style = MaterialTheme.typography.titleLarge)
                    val sub = listOfNotNull(
                        usagePlan(provider, u),
                        u?.at?.takeIf { it > 0 }?.let { relativeTime(it, now).let { r -> if (now - it < 60_000) appString(R.string.chat_usage_sheet_012) else appString(R.string.chat_usage_sheet_011, r) } },
                    ).joinToString(" · ")
                    if (sub.isNotEmpty()) DetailCaption(sub)
                }
                if (refresh.running) LoadingIndicator(Modifier.size(32.dp))
                else DetailRefreshButton(::reload)
            }
            if (u == null || u.windows.isEmpty()) {
                val message = if (u == null) stringResource(R.string.chat_loading) else u.error ?: stringResource(R.string.chat_usage_sheet_010)
                Text(message, color = MaterialTheme.colorScheme.onSurfaceVariant)
            } else UsageDetailCard(spacing = 16.dp, shape = RoundedCornerShape(20.dp)) {
                u.windows.forEach { UsageWindowRow(it) }
            }
            UsageDetailCard(spacing = 6.dp, body = Modifier.fillMaxWidth().padding(16.dp), shape = RoundedCornerShape(20.dp)) {
                UsageTickets(provider, u?.tickets, detail = true)
            }
            UsageCredits(u?.credits, detail = true)
        }
    }
}
