package dev.remotecode.data

import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.emptyFlow

/** null は停止。対象変更時は前の開始待ちや更新を中断する。 */
internal suspend fun <T : Any> Flow<T?>.pollForegroundSession(
    intervalMs: (T) -> Long,
    changes: (T) -> Flow<Unit> = { emptyFlow() },
    initialDelayMs: (T) -> Long = { 0L },
    read: suspend (T, Boolean) -> Unit,
) {
    distinctUntilChanged().collectLatest { target ->
        if (target == null) return@collectLatest
        delay(initialDelayMs(target))
        changes(target).refreshOnChanges({ intervalMs(target).also { require(it > 0) } }) { read(target, it) }
    }
}
