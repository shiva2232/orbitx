package com.shiva2232.orbitx.headless

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.net.VpnService
import android.net.wifi.WifiManager
import android.os.Build
import android.util.Log
import com.shiva2232.orbitx.HomeVpnService
import com.shiva2232.orbitx.OrbitxConfigStore
import com.shiva2232.orbitx.StartForegroundServiceApi26

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != ACTION_BOOT_COMPLETED) return

        val config = OrbitxConfigStore.loadVpn(context)
        if (config == null) {
            Log.i(TAG, "No saved VPN configuration; skipping boot start")
            return
        }

        reconnectSavedWifi(context)
        if (VpnService.prepare(context) != null) {
            Log.e(TAG, "VPN permission has not been granted; run the ADB start command once")
            return
        }

        val serviceIntent = Intent(context, HomeVpnService::class.java)
            .setAction(HomeVpnService.ACTION_START)
            .putExtra(HomeVpnService.EXTRA_PAIRING_HASH, config.pairingHash)
            .putExtra(HomeVpnService.EXTRA_ROLE, config.role)
            .putExtra(HomeVpnService.EXTRA_SECRET, config.secret)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            StartForegroundServiceApi26.start(context, serviceIntent)
        } else {
            context.startService(serviceIntent)
        }
        Log.i(TAG, "Requested VPN autostart")
    }

    @Suppress("DEPRECATION")
    private fun reconnectSavedWifi(context: Context) {
        val ssid = OrbitxConfigStore.loadWifiSsid(context) ?: return
        val wifi = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
        if (wifi == null) {
            Log.e(TAG, "Wi-Fi service is unavailable during boot")
            return
        }
        if (!wifi.isWifiEnabled && !wifi.setWifiEnabled(true)) {
            Log.e(TAG, "Could not enable Wi-Fi during boot")
            return
        }
        val saved = wifi.configuredNetworks
            ?.firstOrNull { it.SSID == quoted(ssid) }
        if (saved == null) {
            Log.e(TAG, "Configured Wi-Fi network is not saved")
            return
        }
        if (!wifi.enableNetwork(saved.networkId, true) || !wifi.reconnect()) {
            Log.e(TAG, "Could not reconnect to the saved Wi-Fi network")
        }
    }

    private fun quoted(value: String): String =
        "\"${value.replace("\\", "\\\\").replace("\"", "\\\"")}\""

    private companion object {
        const val ACTION_BOOT_COMPLETED = "android.intent.action.BOOT_COMPLETED"
        const val TAG = "OrbitXHeadlessBoot"
    }
}
