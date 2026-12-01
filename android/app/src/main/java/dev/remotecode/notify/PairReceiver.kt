package dev.remotecode.notify

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.util.Log
import dev.remotecode.MainActivity
import dev.remotecode.RemoteCodeApp
import kotlinx.coroutines.launch

/** 同じトークンの USB 通知で接続先を更新する。 */
class PairReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val incoming = MainActivity.parsePairUri(intent.getStringExtra("link")?.let(Uri::parse)) ?: return
        runAsync(context) { app ->
            if (app.repository.settingsStore.mergePair(incoming, activeOnly = true)) {
                Log.i("RemoteCode", "接続先を更新しました: ${incoming.url}")
            } else {
                Log.i("RemoteCode", "トークンが違うので接続先の更新を受け入れませんでした")
            }
        }
    }
}

internal fun BroadcastReceiver.runAsync(context: Context, work: suspend (RemoteCodeApp) -> Unit) {
    val app = context.applicationContext as RemoteCodeApp
    val pending = goAsync()
    app.scope.launch {
        try { work(app) } finally { pending.finish() }
    }
}
