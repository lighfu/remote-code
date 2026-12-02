package dev.remotecode.ui.common

import androidx.annotation.StringRes
import androidx.compose.material3.SnackbarHostState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.repeatOnLifecycle
import dev.remotecode.i18n.appString
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

internal suspend inline fun runUiRequest(
    @StringRes errorLabel: Int,
    onError: (String) -> Unit,
    onComplete: () -> Unit = {},
    catchCancellation: Boolean = false,
    request: () -> Unit,
) = runUiRequest({ e -> onError(e.message ?: appString(errorLabel)) }, onComplete, catchCancellation, request)

internal suspend inline fun <T> runUiRequest(
    onError: (Exception) -> T,
    onComplete: () -> Unit = {},
    catchCancellation: Boolean = false,
    request: () -> T,
): T = try {
    request()
} catch (e: Exception) {
    if (!catchCancellation && e is CancellationException) throw e
    onError(e)
} finally {
    onComplete()
}

/** Owns an operation from the click through completion, before publishing its result. */
internal class UiSubmission(private val scope: CoroutineScope) {
    var running by mutableStateOf(false)
        private set

    fun finish() { running = false }

    fun <T> launch(
        onError: suspend (Exception) -> T = { throw it }, onStart: () -> Unit = {}, onComplete: () -> Unit = {},
        onResult: suspend (T) -> Unit = {}, catchCancellation: Boolean = false, beforeFinish: () -> Unit = {},
        request: suspend () -> T,
    ) {
        running = true
        onStart()
        scope.launch {
            val result = runUiRequest({ onError(it) }, catchCancellation = catchCancellation, onComplete = {
                try { beforeFinish() } finally { finish() }
                onComplete()
            }) { request() }
            onResult(result)
        }
    }
}

@Composable
internal fun rememberUiSubmission(key: Any? = Unit): UiSubmission {
    val scope = rememberCoroutineScope()
    return remember(key) { UiSubmission(scope) }
}

internal class UiRead(initiallyLoading: Boolean = false, private val failureMessage: (Exception) -> String) {
    constructor(@StringRes failureLabel: Int) : this(failureMessage = { it.message ?: appString(failureLabel) })

    var loading by mutableStateOf(initiallyLoading)
    var error by mutableStateOf<String?>(null)

    suspend fun load(waitMs: Long = 0, clearError: Boolean = true, read: suspend () -> Unit) {
        loading = true
        if (clearError) error = null
        runUiRequest(onError = { error = failureMessage(it) }, onComplete = { loading = false }) {
            if (waitMs > 0) delay(waitMs)
            read()
        }
    }
}

internal suspend inline fun pollWhileActive(intervalMs: () -> Long, update: () -> Unit) {
    while (currentCoroutineContext().isActive) {
        update()
        delay(intervalMs())
    }
}

internal suspend fun Lifecycle.pollWhileStarted(intervalMs: Long, update: suspend () -> Unit) =
    repeatOnLifecycle(Lifecycle.State.STARTED) { pollWhileActive({ intervalMs }) { update() } }

@Composable
internal fun rememberNow(intervalMs: Long = 1_000, lifecycle: Lifecycle? = null, enabled: Boolean = true): Long {
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(intervalMs, lifecycle, enabled) {
        if (!enabled) return@LaunchedEffect
        if (lifecycle != null) lifecycle.pollWhileStarted(intervalMs) { now = System.currentTimeMillis() }
        else {
            delay(intervalMs)
            pollWhileActive({ intervalMs }) { now = System.currentTimeMillis() }
        }
    }
    return now
}

internal data class PreviewRead<T>(val value: T?, val error: String?, val retry: () -> Unit)

@Composable
internal fun <T : Any> rememberPreviewRead(
    vararg keys: Any?, clear: Boolean = false, missing: String? = null, keepOnMissing: Boolean = false,
    failure: (Exception) -> String = { throw it }, read: suspend () -> T?,
): PreviewRead<T> {
    var value by remember(*keys) { mutableStateOf<T?>(null) }
    var error by remember(*keys) { mutableStateOf<String?>(null) }
    var attempt by remember(*keys) { mutableIntStateOf(0) }
    LaunchedEffect(*keys, attempt) {
        error = null
        if (clear) value = null
        runUiRequest(onError = { error = failure(it) }) {
            val result = read()
            if (result != null || !keepOnMissing) value = result
            if (result == null) error = missing
        }
    }
    return PreviewRead(value, error) { attempt++ }
}

internal fun <T> CoroutineScope.launchSnackbarRequest(
    snackbar: SnackbarHostState,
    @StringRes failureLabel: Int,
    onSuccess: suspend (T) -> Unit = {},
    onReject: () -> Unit = {},
    onHandled: () -> Unit = {},
    request: suspend () -> T,
) = launch {
    runCatching { request() }.onSuccess { onSuccess(it) }.onFailure {
        onReject()
        snackbar.showSnackbar(it.message ?: appString(failureLabel))
    }
    onHandled()
}
