package com.shiva2232.orbitx

import android.content.Context
import android.content.Intent

object StartForegroundServiceApi26 {
    @JvmStatic
    fun start(context: Context, intent: Intent) {
        context.startForegroundService(intent)
    }
}
