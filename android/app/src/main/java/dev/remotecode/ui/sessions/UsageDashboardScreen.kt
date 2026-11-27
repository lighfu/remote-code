package dev.remotecode.ui.sessions

import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.ArrowBack
import androidx.compose.material.icons.automirrored.rounded.Sort
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.lerp
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.text
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.repeatOnLifecycle
import dev.remotecode.R
import dev.remotecode.RemoteCodeApp
import dev.remotecode.data.ConnState
import dev.remotecode.data.ProviderUsage
import dev.remotecode.data.Providers
import dev.remotecode.data.UsageInfo
import dev.remotecode.data.UsageWindow
import dev.remotecode.data.connectionIdentity
import dev.remotecode.i18n.localizedUsageLabel
import dev.remotecode.ui.common.BrandIcon
import dev.remotecode.ui.theme.LocalExtraColors
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlin.math.abs
import kotlin.math.roundToInt

private const val UsageRefreshIntervalMs = 60_000L
private const val DashboardUsageRefreshIntervalMs = 10_000L

@Composable
internal fun UsageAutoRefresh(enabled: Boolean = true, live: Boolean = false) {
    val repo = RemoteCodeApp.instance.repository
    val connection by repo.connection.collectAsStateWithLifecycle()
    val settings by repo.settings.collectAsStateWithLifecycle()
    val identity by repo.activeServerIdentity.collectAsStateWithLifecycle()
    val token = settings?.server?.token
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(lifecycle, enabled, live, connection, token, identity) {
        if (!enabled || connection != ConnState.Connected) return@LaunchedEffect
        val target = repo.api.server?.takeIf { it.token == token && it.connectionIdentity() == identity }
            ?: return@LaunchedEffect
        val interval = if (live) DashboardUsageRefreshIntervalMs else UsageRefreshIntervalMs
        lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (isActive) {
                repo.refreshUsage(expectedServer = target, live = live)
                delay(interval)
            }
        }
    }
}

private data class QuotaRow(val key: String, val provider: String, val window: UsageWindow) {
    val remaining: Int get() = 100 - window.usedPercent.coerceIn(0, 100)
    val resetsAt: Long? get() = window.resetsAt?.takeIf { it > 0 }
    val resetTime: Long get() = resetsAt ?: Long.MAX_VALUE
}

private fun quotaRows(usage: UsageInfo?): List<QuotaRow> = Providers.all.flatMap { provider ->
    val occurrences = mutableMapOf<String, Int>()
    usage?.of(provider)?.windows.orEmpty().map { window ->
        val descriptor = listOf(provider, window.labelKey ?: window.label, window.labelCount?.toString(), window.scopeKey ?: window.scope)
            .joinToString("|") { value -> value?.let { "${it.length}:$it" } ?: "-" }
        val occurrence = occurrences.getOrDefault(descriptor, 0)
        occurrences[descriptor] = occurrence + 1
        QuotaRow("$descriptor|$occurrence", provider, window)
    }
}

private enum class UsageOrder(val label: Int, val comparator: Comparator<QuotaRow>) {
    Remaining(R.string.usage_dashboard_sort_remaining, compareBy(QuotaRow::remaining, QuotaRow::resetTime)),
    Reset(R.string.usage_dashboard_sort_reset, compareBy(QuotaRow::resetTime, QuotaRow::remaining)),
}

@Composable
fun UsageDashboardScreen(onBack: () -> Unit) {
    val repo = RemoteCodeApp.instance.repository
    val usage by repo.usage.collectAsStateWithLifecycle()
    val connection by repo.connection.collectAsStateWithLifecycle()
    val connected = connection == ConnState.Connected
    val scope = rememberCoroutineScope()
    var order by rememberSaveable { mutableStateOf(UsageOrder.Remaining) }
    var showSort by remember { mutableStateOf(false) }
    var showAccountDetails by rememberSaveable { mutableStateOf(false) }
    var refreshing by remember { mutableStateOf(false) }
    UsageAutoRefresh(live = true)

    val quotas = remember(usage, order) { quotaRows(usage).sortedWith(order.comparator) }
    val quotaGroups = remember(quotas) { quotas.groupBy(QuotaRow::provider) }
    val providers = Providers.all.filter { it in quotaGroups }
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    val hasResetTimes = quotas.any { it.resetsAt != null }
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(lifecycle, hasResetTimes) {
        if (hasResetTimes) lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) {
            while (isActive) {
                now = System.currentTimeMillis()
                delay(10_000L)
            }
        }
    }
    val accounts = remember(usage) {
        Providers.all.associateWith { usage?.of(it) }.filterValues { summary ->
            summary == null || summary.windows.isEmpty() || !summary.error.isNullOrBlank() ||
                (summary.tickets?.available ?: 0) > 0 || summary.credits?.hasCredits == true || summary.credits?.unlimited == true
        }
    }
    val hasAccountToggle = quotas.isNotEmpty() && accounts.isNotEmpty()

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(stringResource(R.string.screen_usage_card_007)) },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(Icons.AutoMirrored.Rounded.ArrowBack, stringResource(R.string.chat_back))
                    }
                },
                actions = {
                    if (quotaGroups.values.any { it.size > 1 }) Box {
                        IconButton(onClick = { showSort = true }) {
                            Icon(Icons.AutoMirrored.Rounded.Sort, stringResource(R.string.usage_dashboard_sort))
                        }
                        DropdownMenu(expanded = showSort, onDismissRequest = { showSort = false }) {
                            UsageOrder.entries.forEach { option ->
                                DropdownMenuItem(
                                    text = { Text(stringResource(option.label)) },
                                    onClick = {
                                        order = option
                                        showSort = false
                                    },
                                    modifier = Modifier.semantics { selected = order == option },
                                    trailingIcon = if (order == option) {
                                        { Icon(Icons.Rounded.Check, contentDescription = null) }
                                    } else null,
                                )
                            }
                        }
                    }
                    IconButton(enabled = connected && !refreshing, onClick = {
                        val target = repo.api.server?.takeIf { it.token == repo.settings.value?.server?.token }
                            ?: return@IconButton
                        refreshing = true
                        scope.launch {
                            try {
                                repo.refreshUsage(force = true, expectedServer = target)
                            } finally {
                                refreshing = false
                            }
                        }
                    }) {
                        Icon(Icons.Rounded.Refresh, stringResource(R.string.screen_usage_card_008))
                    }
                },
            )
        },
    ) { padding ->
        BoxWithConstraints(Modifier.fillMaxSize().padding(padding)) {
            val typography = MaterialTheme.typography
            val fontScale = LocalDensity.current.fontScale
            val groupHeight = (typography.titleLarge.lineHeight.value.dp * fontScale + 12.dp).coerceAtLeast(40.dp)
            val groupSpacing = 8.dp
            val topInset = 4.dp
            val bottomInset = 8.dp
            val noticeHeight = if (connected) 0.dp else 32.dp
            val footerHeight = if (hasAccountToggle) {
                (typography.labelLarge.lineHeight.value.dp * fontScale + 24.dp).coerceAtLeast(48.dp)
            } else 0.dp
            val reservedHeight = topInset + bottomInset + noticeHeight + footerHeight +
                groupHeight * providers.size + groupSpacing * (providers.size - 1).coerceAtLeast(0)
            val rowMinHeight = ((maxHeight - reservedHeight) / quotas.size.coerceAtLeast(1)).coerceAtLeast(0.dp)
            val largeMetricsHeight = (typography.headlineMedium.lineHeight.value + typography.bodyLarge.lineHeight.value).dp *
                fontScale + 13.dp
            val largeMetrics = rowMinHeight >= largeMetricsHeight

            LazyColumn(
                modifier = Modifier.fillMaxSize(),
                contentPadding = PaddingValues(start = 10.dp, top = topInset, end = 10.dp, bottom = bottomInset),
            ) {
                if (!connected) item {
                    Text(
                        stringResource(R.string.screen_sessions_012),
                        modifier = Modifier.heightIn(min = noticeHeight).padding(bottom = 8.dp),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                providers.forEachIndexed { groupIndex, provider ->
                    val rows = quotaGroups.getValue(provider)
                    item(key = "provider:$provider") {
                        QuotaProviderHeader(
                            provider,
                            Modifier.padding(top = if (groupIndex == 0) 0.dp else groupSpacing).height(groupHeight),
                        )
                    }
                    itemsIndexed(rows, key = { _, quota -> quota.key }) { index, quota ->
                        QuotaGauge(quota, now, rowMinHeight, largeMetrics, last = index == rows.lastIndex)
                    }
                }
                if (hasAccountToggle) item(key = "account-toggle") {
                    TextButton(
                        onClick = { showAccountDetails = !showAccountDetails },
                        modifier = Modifier.heightIn(min = footerHeight),
                    ) {
                        Text(stringResource(R.string.usage_dashboard_account))
                        Icon(if (showAccountDetails) Icons.Rounded.ExpandLess else Icons.Rounded.ExpandMore, null)
                    }
                }
                if (quotas.isEmpty() || showAccountDetails) {
                    accounts.forEach { (id, summary) ->
                        item(key = "account:$id") {
                            Box(Modifier.padding(bottom = 8.dp)) { UsageAccountCard(id, summary, connected) }
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun QuotaProviderHeader(provider: String, modifier: Modifier = Modifier) {
    Surface(
        modifier = modifier,
        shape = RoundedCornerShape(topStart = 18.dp, topEnd = 18.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
    ) {
        Row(
            Modifier.fillMaxSize().padding(horizontal = 14.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            BrandIcon(provider, 26.dp, Modifier.clearAndSetSemantics {})
            Text(
                Providers.label(provider),
                modifier = Modifier.semantics { heading() },
                style = MaterialTheme.typography.titleLarge,
                fontWeight = FontWeight.SemiBold,
            )
        }
    }
}

@Composable
private fun QuotaGauge(quota: QuotaRow, now: Long, minHeight: Dp, largeMetrics: Boolean, last: Boolean) {
    val color = usageColor(quota.window.usedPercent)
    val animatedRemaining by animateFloatAsState(quota.remaining.toFloat(), tween(850), label = "remaining quota")
    val highlight = remember { Animatable(0f) }
    var previousRemaining by remember { mutableIntStateOf(quota.remaining) }
    var change by remember { mutableIntStateOf(0) }
    LaunchedEffect(quota.remaining) {
        if (previousRemaining != quota.remaining) {
            change = quota.remaining - previousRemaining
            previousRemaining = quota.remaining
            highlight.snapTo(1f)
            launch { highlight.animateTo(0f, tween(1800)) }
            delay(4000L)
            change = 0
        }
    }
    val remainingText = stringResource(R.string.screen_usage_card_017, quota.remaining)
    val resetsAt = quota.resetsAt
    val reset = when {
        resetsAt == null -> quota.window.resetsText?.takeIf { it.isNotBlank() }
            ?.let { stringResource(R.string.screen_usage_card_016, it) }
            ?: stringResource(R.string.usage_dashboard_reset_unknown)
        resetsAt <= now -> stringResource(R.string.usage_dashboard_reset_pending)
        resetsAt - now < 60_000L -> stringResource(R.string.screen_usage_card_001)
        else -> untilText(resetsAt, now, includeReset = false).orEmpty()
    }
    val colors = MaterialTheme.colorScheme
    val changeColor = if (change > 0) LocalExtraColors.current.success else color
    val typography = MaterialTheme.typography
    val bottomCorner = if (last) 18.dp else 0.dp
    val dividerHeight = if (last) 0.dp else 1.dp
    Surface(
        shape = RoundedCornerShape(bottomStart = bottomCorner, bottomEnd = bottomCorner),
        color = lerp(colors.surfaceContainer, changeColor, highlight.value * 0.32f),
    ) {
        Column(Modifier.fillMaxWidth()) {
            Row(
                modifier = Modifier.fillMaxWidth()
                    .heightIn(min = (minHeight - dividerHeight).coerceAtLeast(0.dp))
                    .padding(horizontal = 14.dp, vertical = if (largeMetrics) 6.dp else 4.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1.4f), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                    Row(
                        horizontalArrangement = Arrangement.spacedBy(6.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            localizedUsageLabel(quota.window),
                            modifier = Modifier.weight(1f),
                            style = MaterialTheme.typography.bodyMedium,
                            fontWeight = FontWeight.Medium,
                        )
                        if (change != 0) {
                            val description = stringResource(
                                if (change > 0) R.string.usage_dashboard_change_increased else R.string.usage_dashboard_change_decreased,
                                abs(change),
                            )
                            Surface(color = changeColor.copy(alpha = 0.16f), shape = RoundedCornerShape(5.dp)) {
                                Text(
                                    stringResource(R.string.usage_dashboard_change_amount, change),
                                    modifier = Modifier.padding(horizontal = 5.dp, vertical = 2.dp).clearAndSetSemantics {
                                        text = AnnotatedString(description)
                                        liveRegion = LiveRegionMode.Polite
                                    },
                                    style = MaterialTheme.typography.labelSmall,
                                    fontWeight = FontWeight.SemiBold,
                                    color = changeColor,
                                )
                            }
                        }
                    }
                    LinearProgressIndicator(
                        progress = { (animatedRemaining / 100f).coerceIn(0f, 1f) },
                        modifier = Modifier.fillMaxWidth().height(4.dp).clearAndSetSemantics {},
                        color = color,
                        trackColor = colors.surfaceContainerHighest,
                        gapSize = 0.dp,
                        drawStopIndicator = {},
                    )
                }
                Column(Modifier.weight(1f), horizontalAlignment = Alignment.End) {
                    Text(
                        stringResource(R.string.usage_dashboard_remaining_percent, animatedRemaining.roundToInt()),
                        modifier = Modifier.clearAndSetSemantics { text = AnnotatedString(remainingText) },
                        style = (if (largeMetrics) typography.headlineMedium else typography.titleLarge)
                            .copy(fontFeatureSettings = "tnum"),
                        fontWeight = FontWeight.SemiBold,
                        color = color,
                        textAlign = TextAlign.End,
                    )
                    Text(
                        reset,
                        style = (if (largeMetrics) typography.bodyLarge else typography.bodyMedium)
                            .copy(fontFeatureSettings = "tnum"),
                        color = colors.onSurfaceVariant,
                        fontWeight = FontWeight.Medium,
                        textAlign = TextAlign.End,
                    )
                }
            }
            if (!last) {
                HorizontalDivider(
                    modifier = Modifier.padding(horizontal = 14.dp),
                    thickness = dividerHeight,
                    color = colors.outlineVariant.copy(alpha = 0.55f),
                )
            }
        }
    }
}

@Composable
private fun UsageAccountCard(provider: String, usage: ProviderUsage?, connected: Boolean) {
    Surface(shape = MaterialTheme.shapes.large, color = MaterialTheme.colorScheme.surfaceContainer) {
        Column(Modifier.fillMaxWidth().padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                BrandIcon(provider, 24.dp)
                Text(Providers.label(provider), style = MaterialTheme.typography.titleMedium)
            }
            val status = when {
                !usage?.error.isNullOrBlank() -> usage.error
                usage == null && connected -> stringResource(R.string.screen_usage_card_009)
                usage?.windows.isNullOrEmpty() -> stringResource(R.string.screen_usage_card_010)
                else -> null
            }
            if (status != null) Text(status, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            UsageAccountDetails(provider, usage, expanded = true)
        }
    }
}
