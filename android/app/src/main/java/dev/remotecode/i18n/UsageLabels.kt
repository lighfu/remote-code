package dev.remotecode.i18n

import dev.remotecode.R
import dev.remotecode.data.Providers
import dev.remotecode.data.ProviderUsage
import dev.remotecode.data.Ticket
import dev.remotecode.data.UsageWindow

private class UsageLabel(val resource: Int, val legacy: Regex, private val counted: Boolean = false) {
    fun text(strings: AppStringResolver, count: String?): String? =
        if (counted) count?.let { strings.text(resource, it) } else strings.text(resource)
}

private val usagePeriods = mapOf(
    "week" to UsageLabel(R.string.core_usage_week, Regex("今週|Weekly")),
    "short_term" to UsageLabel(R.string.core_usage_short_term, Regex("短期|Short-term")),
    "long_term" to UsageLabel(R.string.core_usage_long_term, Regex("長期|Long-term")),
    "hours" to UsageLabel(R.string.core_usage_hours, Regex("([0-9]+)(?:時間|h| hours?)", RegexOption.IGNORE_CASE), counted = true),
    "days" to UsageLabel(R.string.core_usage_days, Regex("([0-9]+)(?:日|d| days?)", RegexOption.IGNORE_CASE), counted = true),
)

private val usageScopes = mapOf(
    "all_models" to UsageLabel(R.string.core_usage_all_models, Regex("全モデル|All models")),
    "by_model" to UsageLabel(R.string.core_usage_by_model, Regex("モデル別|By model")),
    "oauth_apps" to UsageLabel(R.string.core_usage_oauth_apps, Regex("OAuth アプリ|OAuth apps")),
    "limit" to UsageLabel(R.string.core_usage_limit, Regex("利用枠|Usage quota")),
)

private val scopedUsage = Regex("^(.+?)[（(](.+)[）)]$")

private fun usagePeriod(label: String, strings: AppStringResolver): String? {
    val value = label.trim()
    return usagePeriods.values.firstNotNullOfOrNull { period ->
        period.legacy.matchEntire(value)?.let { period.text(strings, it.groupValues.getOrNull(1)) }
    }
}

fun localizedUsageLabel(label: String, strings: AppStringResolver = applicationStrings): String {
    usagePeriod(label, strings)?.let { return it }
    val match = scopedUsage.matchEntire(label) ?: return label
    val period = usagePeriod(match.groupValues[1], strings) ?: return label
    val rawScope = match.groupValues[2]
    val scope = strings.findServerLabel(rawScope) { candidate ->
        usageScopes.values.firstOrNull { it.legacy.matches(candidate) }?.resource
    } ?: rawScope
    return strings.text(R.string.core_usage_scoped, period, scope)
}

val UsageWindow.weekly: Boolean get() = labelKey?.let { it == "week" }
    ?: (label == "今週" || label.startsWith("今週（") || label == "This week" || label.startsWith("This week ("))
val UsageWindow.displayScope: String? get() = scope ?: when {
    label.startsWith("今週（") -> label.removePrefix("今週（").removeSuffix("）")
    label.startsWith("This week (") -> label.removePrefix("This week (").removeSuffix(")")
    else -> null
}
val UsageWindow.allModels: Boolean get() = scopeKey == "all_models" || displayScope.orEmpty().let {
    it == "all models" || usageScopes.getValue("all_models").legacy.matches(it)
}

fun localizedUsageLabel(window: UsageWindow, strings: AppStringResolver = applicationStrings): String {
    val period = usagePeriods[window.labelKey]?.text(strings, window.labelCount?.toString())
        ?: return localizedUsageLabel(window.label, strings)
    val scope = usageScopes[window.scopeKey]?.let { strings.text(it.resource) } ?: window.scope
    return if (scope.isNullOrBlank()) period else strings.text(R.string.core_usage_scoped, period, scope)
}

fun localizedUsageNote(provider: String, usage: ProviderUsage?, strings: AppStringResolver = applicationStrings): String? =
    if (usage?.noteKey == "subscription" || provider == Providers.CLAUDE && usage?.note == "サブスクリプションで利用中") {
        strings.text(R.string.core_usage_subscription)
    } else usage?.note

fun localizedTicketTitle(provider: String, ticket: Ticket, strings: AppStringResolver = applicationStrings): String {
    val legacyScope = ticket.title.removeSurrounding("リセット券（", "）").takeUnless { it == ticket.title }
    val key = ticket.titleKey ?: if (provider == Providers.CLAUDE) when (ticket.title) {
        "リセット券（週の上限・全モデル）" -> "weekly_all"
        "リセット券（モデル別の週の上限）" -> "weekly_model"
        "5時間の上限のリセット（週 1 回）" -> "session_weekly"
        else -> "weekly_scoped".takeIf { legacyScope != null }
    } else null
    return when (key) {
        "weekly_all" -> strings.text(R.string.core_usage_ticket_weekly_all)
        "weekly_model" -> strings.text(R.string.core_usage_ticket_weekly_model)
        "weekly_scoped" -> (ticket.scope ?: legacyScope)?.let { strings.text(R.string.core_usage_ticket_weekly_scoped, it) } ?: ticket.title
        "session_weekly" -> strings.text(R.string.core_usage_ticket_session_weekly)
        "reset_limit" -> strings.text(R.string.core_usage_ticket_reset_limit)
        else -> ticket.title
    }
}
