package dev.remotecode.ui.settings

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Paid
import dev.remotecode.ui.common.TextButtonDialog
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import dev.remotecode.R
import dev.remotecode.data.Meta
import dev.remotecode.data.inferRegionalCurrency
import dev.remotecode.data.isMonetaryCurrency
import dev.remotecode.data.regionalCurrencyRate
import dev.remotecode.ui.common.SettingsSegment
import dev.remotecode.ui.common.UiSubmission
import java.util.Currency
import java.util.Locale

@Composable
internal fun RegionalCurrencySettingsItem(
    selectedCode: String?,
    meta: Meta?,
    onSave: suspend (String?) -> Unit,
) {
    val locale = LocalConfiguration.current.locales[0]
    val inferredCode = remember(locale) { inferRegionalCurrency(locale) }
    val code = selectedCode ?: inferredCode
    val title = stringResource(R.string.settings_local_currency)
    val automatic = stringResource(R.string.settings_local_currency_automatic, inferredCode)
    val scope = rememberCoroutineScope()
    var showPicker by rememberSaveable { mutableStateOf(false) }

    SettingsSegment(
        title = title,
        leading = { Icon(Icons.Rounded.Paid, null) },
        supporting = {
            Column {
                Text(if (selectedCode == null) automatic else currencyName(code, locale) + " · " + code)
                if (regionalCurrencyRate(code, meta) == null) {
                    Text(stringResource(R.string.settings_local_currency_rate_unavailable))
                }
            }
        },
    ) { showPicker = true }

    if (showPicker) {
        val rateCodes = meta?.usdRates?.keys.orEmpty()
        val choices = remember(rateCodes, inferredCode, selectedCode, locale) {
            (countryCurrencies + rateCodes + listOfNotNull(inferredCode, selectedCode))
                .filter(::isMonetaryCurrency)
                .sorted()
                .map { CurrencyChoice(it, currencyName(it, locale)) }
        }
        var query by rememberSaveable { mutableStateOf("") }
        val saveCurrency = remember { UiSubmission(scope) }
        var saveFailed by rememberSaveable { mutableStateOf(false) }
        val matching = remember(choices, query) {
            val term = query.trim()
            choices.filter { it.code.contains(term, ignoreCase = true) || it.name.contains(term, ignoreCase = true) }
        }

        fun select(code: String?) {
            if (saveCurrency.running) return
            saveCurrency.launch(onStart = { saveFailed = false }, onError = { saveFailed = true }) {
                onSave(code)
                showPicker = false
            }
        }

        TextButtonDialog(
            onDismiss = { if (!saveCurrency.running) showPicker = false },
            title = title,
            confirmLabel = R.string.locale_cancel,
            enabled = !saveCurrency.running,
        ) {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(
                    value = query,
                    onValueChange = { query = it },
                    modifier = Modifier.fillMaxWidth(),
                    label = { Text(stringResource(R.string.settings_local_currency_search)) },
                    singleLine = true,
                )
                LazyColumn(Modifier.fillMaxWidth().heightIn(max = 320.dp).selectableGroup()) {
                    item {
                        CurrencyOption(automatic, null, selectedCode == null, !saveCurrency.running) { select(null) }
                    }
                    items(matching, key = { it.code }) { currency ->
                        CurrencyOption(currency.name, currency.code, selectedCode == currency.code, !saveCurrency.running) {
                            select(currency.code)
                        }
                    }
                    if (matching.isEmpty()) item { Text(stringResource(R.string.settings_local_currency_no_match)) }
                }
                if (saveFailed) {
                    Text(stringResource(R.string.chat_chat_screen_038), color = MaterialTheme.colorScheme.error)
                }
            }
        }
    }
}

@Composable
private fun CurrencyOption(title: String, code: String?, selected: Boolean, enabled: Boolean, onClick: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().heightIn(min = 48.dp)
            .selectable(selected = selected, enabled = enabled, role = Role.RadioButton, onClick = onClick),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        RadioButton(selected = selected, onClick = null, enabled = enabled, modifier = Modifier.padding(end = 12.dp))
        Column(Modifier.padding(vertical = 6.dp)) {
            Text(title)
            if (code != null) Text(code, style = MaterialTheme.typography.bodySmall)
        }
    }
}

private data class CurrencyChoice(val code: String, val name: String)

private fun currencyName(code: String, locale: Locale): String = Currency.getInstance(code).getDisplayName(locale)

private val countryCurrencies by lazy {
    Locale.getISOCountries().mapNotNullTo(mutableSetOf()) { region ->
        runCatching { Currency.getInstance(Locale.Builder().setRegion(region).build())?.currencyCode }.getOrNull()
    }
}
