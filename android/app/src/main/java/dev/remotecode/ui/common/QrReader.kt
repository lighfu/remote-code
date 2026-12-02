package dev.remotecode.ui.common

import android.app.Activity
import android.content.Intent
import android.net.Uri
import android.provider.MediaStore

private const val GOOGLE_APP = "com.google.android.googlequicksearchbox"
private const val LENS_APP = "com.google.ar.lens"

/** Lens → カメラの順に試し、起動できた時点で終了する。 */
internal fun openQrReader(activity: Activity): Boolean {
    val candidates = buildList {
        add(Intent(Intent.ACTION_MAIN)
            .setClassName(GOOGLE_APP, "com.google.android.apps.search.lens.LensExportedActivity")
            .putExtra("LensHomescreenShortcut", true))
        activity.packageManager.getLaunchIntentForPackage(LENS_APP)?.let(::add)
        add(Intent(Intent.ACTION_VIEW, Uri.parse("googleapp://lens")).setPackage(GOOGLE_APP))
        add(Intent(MediaStore.INTENT_ACTION_STILL_IMAGE_CAMERA))
    }
    return candidates.any { intent -> runCatching { activity.startActivity(intent) }.isSuccess }
}
