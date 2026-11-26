package com.shiva2232.orbitx

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import android.os.Build

object NotificationApi26 {
    @JvmStatic
    fun createChannel(context: Context, channelId: String) {
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.createNotificationChannel(
            NotificationChannel(channelId, "OrbitX VPN", NotificationManager.IMPORTANCE_LOW),
        )
    }

    @JvmStatic
    fun build(context: Context, channelId: String): Notification =
        Notification.Builder(context, channelId)
            .setContentTitle("OrbitX VPN")
            .setContentText("Peer VPN service is active")
            .setSmallIcon(android.R.drawable.stat_sys_warning)
            .setOngoing(true)
            .build()
}
