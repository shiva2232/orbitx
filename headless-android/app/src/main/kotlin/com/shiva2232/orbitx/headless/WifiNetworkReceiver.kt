package com.shiva2232.orbitx.headless

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.app.Activity
import android.net.wifi.WifiConfiguration
import android.net.wifi.WifiManager
import android.os.Build
import android.os.SystemClock
import android.util.Log
import com.shiva2232.orbitx.OrbitxConfigStore

class WifiNetworkReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == ACTION_CONFIGURE_WIFI) {
            configureWifiAsync(context, intent)
            return
        }

        val result = when (intent.action) {
            ACTION_SCAN_WIFI -> scanWifi(context)
            ACTION_GET_SCAN_RESULTS -> getScanResults(context)
            else -> return
        }

        val success = result.startsWith("OK:")
        setResultCode(if (success) Activity.RESULT_OK else Activity.RESULT_CANCELED)
        setResultData(result)
        Log.i(TAG, result)
    }

    private fun configureWifiAsync(context: Context, intent: Intent) {
        val pendingResult = goAsync()
        val ssid = intent.getStringExtra(EXTRA_SSID)
        val security = intent.getStringExtra(EXTRA_SECURITY)?.lowercase()
        val password = intent.getStringExtra(EXTRA_PASSWORD).orEmpty()
        val hidden = intent.getBooleanExtra(EXTRA_HIDDEN, false)

        Thread({
            try {
                val result = when {
                    ssid.isNullOrEmpty() -> "ERROR: SSID is required."
                    ssid.toByteArray(Charsets.UTF_8).size > 32 ->
                        "ERROR: SSID must be at most 32 UTF-8 bytes."
                    Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q ->
                        "ERROR: Android 10+ restricts this legacy Wi-Fi API; use the device's supported system Wi-Fi command."
                    else -> configureLegacyNetwork(context, ssid, security, password, hidden)
                }
                pendingResult.setResultCode(if (result.startsWith("OK:")) Activity.RESULT_OK else Activity.RESULT_CANCELED)
                pendingResult.setResultData(result)
                Log.i(TAG, result)
            } catch (error: Exception) {
                val message = "ERROR: Wi-Fi setup failed: ${error.message ?: error.javaClass.simpleName}"
                pendingResult.setResultCode(Activity.RESULT_CANCELED)
                pendingResult.setResultData(message)
                Log.e(TAG, message, error)
            } finally {
                pendingResult.finish()
            }
        }, "orbitx-headless-wifi-config").start()
    }

    @Suppress("DEPRECATION")
    private fun configureLegacyNetwork(
        context: Context,
        ssid: String,
        security: String?,
        password: String,
        hidden: Boolean,
    ): String {
        val wifi = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
            ?: return "ERROR: Android Wi-Fi service is unavailable."
        val deadline = SystemClock.elapsedRealtime() + WIFI_ENABLE_TIMEOUT_MS
        if (!wifi.isWifiEnabled && !wifi.setWifiEnabled(true)) {
            return "ERROR: Android could not enable Wi-Fi."
        }
        while (!wifi.isWifiEnabled && SystemClock.elapsedRealtime() < deadline) {
            SystemClock.sleep(WIFI_POLL_INTERVAL_MS)
        }
        if (!wifi.isWifiEnabled) {
            return "ERROR: Wi-Fi did not enable before the setup timeout."
        }

        var networks = wifi.configuredNetworks
        while (networks == null && SystemClock.elapsedRealtime() < deadline) {
            SystemClock.sleep(WIFI_POLL_INTERVAL_MS)
            networks = wifi.configuredNetworks
        }
        if (networks == null) {
            return "ERROR: Android's configured Wi-Fi list is unavailable."
        }

        val config = WifiConfiguration().apply {
            SSID = quoted(ssid)
            hiddenSSID = hidden
            when (security) {
                "open" -> allowedKeyManagement.set(WifiConfiguration.KeyMgmt.NONE)
                "wpa2" -> {
                    if (!isValidWpa2Key(password)) {
                        return "ERROR: WPA2 key must be an 8–63 character passphrase or a 64-digit hexadecimal PSK."
                    }
                    preSharedKey = if (password.length == 64) password else quoted(password)
                    allowedKeyManagement.set(WifiConfiguration.KeyMgmt.WPA_PSK)
                }
                "wep" -> {
                    if (!isValidWepKey(password)) {
                        return "ERROR: WEP key must be 5/13 ASCII characters or 10/26 hexadecimal characters."
                    }
                    wepKeys[0] = if (password.length == 10 || password.length == 26) {
                        password
                    } else {
                        quoted(password)
                    }
                    wepTxKeyIndex = 0
                    allowedKeyManagement.set(WifiConfiguration.KeyMgmt.NONE)
                    allowedAuthAlgorithms.set(WifiConfiguration.AuthAlgorithm.OPEN)
                    allowedAuthAlgorithms.set(WifiConfiguration.AuthAlgorithm.SHARED)
                    allowedGroupCiphers.set(WifiConfiguration.GroupCipher.WEP40)
                    allowedGroupCiphers.set(WifiConfiguration.GroupCipher.WEP104)
                }
                else -> return "ERROR: security must be open, wpa2, or wep."
            }
        }

        return try {
            val existing = networks.firstOrNull { it.SSID == config.SSID }
            if (existing != null) config.networkId = existing.networkId

            val networkId = if (existing == null) {
                wifi.addNetwork(config)
            } else {
                wifi.updateNetwork(config)
            }
            if (networkId < 0) return "ERROR: Android could not save the Wi-Fi network."
            if (!wifi.saveConfiguration()) {
                return "ERROR: Android could not persist the Wi-Fi network."
            }
            if (!wifi.enableNetwork(networkId, true)) {
                return "ERROR: Android could not select the Wi-Fi network."
            }
            if (!wifi.reconnect()) return "ERROR: Android could not reconnect to Wi-Fi."
            OrbitxConfigStore.saveWifiSsid(context, ssid)
            "OK: Android is connecting to ${quoted(ssid)}."
        } catch (error: SecurityException) {
            "ERROR: Wi-Fi configuration permission denied: ${error.message}"
        } catch (error: IllegalStateException) {
            "ERROR: Wi-Fi setup failed: ${error.message}"
        }
    }

    @Suppress("DEPRECATION")
    private fun scanWifi(context: Context): String {
        val wifi = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
            ?: return "ERROR: Android Wi-Fi service is unavailable."
        if (!wifi.isWifiEnabled) {
            return if (wifi.setWifiEnabled(true)) {
                "OK: Wi-Fi enable requested; scan again in a few seconds."
            } else {
                "ERROR: Android could not enable Wi-Fi for scanning."
            }
        }
        return if (wifi.startScan()) {
            "OK: Wi-Fi scan started; request results in a few seconds."
        } else {
            "ERROR: Android did not start a Wi-Fi scan."
        }
    }

    @Suppress("DEPRECATION")
    private fun getScanResults(context: Context): String {
        val wifi = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
            ?: return "ERROR: Android Wi-Fi service is unavailable."
        val results = wifi.scanResults.orEmpty()
            .filter { it.SSID.isNotBlank() }
            .distinctBy { it.SSID }
            .sortedByDescending { it.level }
        if (results.isEmpty()) return "ERROR: No visible Wi-Fi networks found."
        return "OK:\n" + results.joinToString("\n") {
            "${it.SSID}\t${securityFromCapabilities(it.capabilities)}\t${it.level} dBm"
        }
    }

    private fun securityFromCapabilities(capabilities: String): String = when {
        capabilities.contains("WEP", ignoreCase = true) -> "wep"
        capabilities.contains("PSK", ignoreCase = true) -> "wpa2"
        else -> "open"
    }

    private fun isValidWepKey(key: String): Boolean =
        key.length == 5 || key.length == 13 ||
            (key.length == 10 || key.length == 26) && key.all { it.isDigit() || it.lowercaseChar() in 'a'..'f' }

    private fun isValidWpa2Key(key: String): Boolean =
        key.length in 8..63 ||
            key.length == 64 && key.all { it.isDigit() || it.lowercaseChar() in 'a'..'f' }

    private fun quoted(value: String): String =
        "\"${value.replace("\\", "\\\\").replace("\"", "\\\"")}\""

    private companion object {
        const val WIFI_ENABLE_TIMEOUT_MS = 8_000L
        const val WIFI_POLL_INTERVAL_MS = 250L
        const val ACTION_CONFIGURE_WIFI = "com.shiva2232.orbitx.headless.CONFIGURE_WIFI"
        const val ACTION_SCAN_WIFI = "com.shiva2232.orbitx.headless.SCAN_WIFI"
        const val ACTION_GET_SCAN_RESULTS = "com.shiva2232.orbitx.headless.GET_WIFI_SCAN_RESULTS"
        const val EXTRA_SSID = "ssid"
        const val EXTRA_SECURITY = "security"
        const val EXTRA_PASSWORD = "password"
        const val EXTRA_HIDDEN = "hidden"
        const val TAG = "OrbitXHeadlessWifi"
    }
}
