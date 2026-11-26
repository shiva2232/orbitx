package com.shiva2232.orbitx

import android.app.Notification
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.net.ConnectivityManager
import android.net.VpnService
import android.os.Build
import android.os.ParcelFileDescriptor
import android.util.Log

private const val NOTIFICATION_ID = 1
private const val CHANNEL_ID = "orbitx_vpn"
private const val TAG = "OrbitXHeadlessVpn"

class HomeVpnService : VpnService() {
    @Volatile
    private var activeTunFd = -1

    private val networkReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            if (intent.action == ConnectivityManager.CONNECTIVITY_ACTION && activeTunFd != -1) {
                VpnBridge.notifyNetworkChanged()
            }
        }
    }

    override fun onCreate() {
        super.onCreate()
        instance = this
        registerReceiver(networkReceiver, IntentFilter(ConnectivityManager.CONNECTIVITY_ACTION))
        createNotificationChannel()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        startForeground(NOTIFICATION_ID, buildNotification())
        when (intent?.action) {
            ACTION_START -> {
                val pairingHash = intent.getStringExtra(EXTRA_PAIRING_HASH).orEmpty()
                val role = intent.getStringExtra(EXTRA_ROLE).orEmpty()
                val secret = intent.getStringExtra(EXTRA_SECRET).orEmpty()
                Thread {
                    startTunnel(pairingHash, role, secret)
                }.start()
            }
            ACTION_STOP -> {
                cleanupResources()
                stopSelf()
            }
        }
        return START_NOT_STICKY
    }

    private fun startTunnel(pairingHash: String, role: String, secret: String) {
        if (pairingHash.isBlank() || secret.isBlank() || role !in setOf("server", "client")) {
            Log.e(TAG, "Start requires a pairing hash, secret, and server/client role")
            stopSelf()
            return
        }

        cleanupNativeOnly()
        val isServer = role == "server"
        val normalizedRole = if (isServer) "master" else "slave"
        val internalIp = if (isServer) "10.0.0.1" else "10.0.0.2"

        try {
            val pfd = Builder()
                .setSession("OrbitX")
                .setMtu(1280)
                .addAddress(internalIp, 24)
                .addRoute("10.0.0.0", 24)
                .establish() ?: error("VPN establish() returned no tunnel")

            val fd = pfd.detachFd()
            activeTunFd = fd
            val submitResult = VpnBridge.submitTunFd(fd)
            if (submitResult != 0) {
                closeRawFd(fd)
                activeTunFd = -1
                error("Submitting the VPN tunnel failed (code $submitResult)")
            }

            val engineResult = VpnBridge.startEngine(pairingHash, normalizedRole, secret)
            if (engineResult != 0) {
                if (engineResult in -3..-1) closeRawFd(fd)
                activeTunFd = -1
                VpnBridge.stopEngine()
                error("VPN engine failed to start (code $engineResult)")
            }
            Log.i(TAG, "VPN engine started as $role")
        } catch (error: Exception) {
            Log.e(TAG, "VPN startup failed", error)
            cleanupResources()
            stopSelf()
        }
    }

    private fun buildNotification(): Notification {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            return NotificationApi26.build(this, CHANNEL_ID)
        }
        @Suppress("DEPRECATION")
        return Notification.Builder(this)
            .setContentTitle("OrbitX VPN")
            .setContentText("Peer VPN service is active")
            .setSmallIcon(android.R.drawable.stat_sys_warning)
            .setOngoing(true)
            .build()
    }

    private fun createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationApi26.createChannel(this, CHANNEL_ID)
        }
    }

    private fun cleanupNativeOnly() {
        try {
            VpnBridge.stopEngine()
        } catch (error: RuntimeException) {
            Log.e(TAG, "Could not stop the VPN engine", error)
        }
        activeTunFd = -1
    }

    private fun cleanupResources() {
        cleanupNativeOnly()
    }

    private fun closeRawFd(fd: Int) {
        try {
            ParcelFileDescriptor.adoptFd(fd).close()
        } catch (error: Exception) {
            Log.e(TAG, "Could not close tunnel descriptor", error)
        }
    }

    override fun onDestroy() {
        unregisterReceiver(networkReceiver)
        cleanupResources()
        instance = null
        super.onDestroy()
    }

    companion object {
        const val ACTION_START = "com.shiva2232.orbitx.headless.START_VPN"
        const val ACTION_STOP = "com.shiva2232.orbitx.headless.STOP_VPN"
        const val EXTRA_PAIRING_HASH = "pairingHash"
        const val EXTRA_ROLE = "role"
        const val EXTRA_SECRET = "presharedSecret"

        @Volatile
        private var instance: HomeVpnService? = null

        @JvmStatic
        fun protectSocketFromNative(fd: Int): Boolean = instance?.protect(fd) ?: false
    }
}
