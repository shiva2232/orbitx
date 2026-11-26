package com.shiva2232.orbitx

import android.content.Context

internal object OrbitxConfigStore {
    private const val PREFERENCES = "orbitx_headless"
    private const val WIFI_SSID = "wifi_ssid"
    private const val PAIRING_HASH = "pairing_hash"
    private const val VPN_ROLE = "vpn_role"
    private const val VPN_SECRET = "vpn_secret"

    data class VpnConfig(val pairingHash: String, val role: String, val secret: String)

    fun saveWifiSsid(context: Context, ssid: String) {
        preferences(context).edit().putString(WIFI_SSID, ssid).apply()
    }

    fun saveVpn(context: Context, pairingHash: String, role: String, secret: String) {
        preferences(context).edit()
            .putString(PAIRING_HASH, pairingHash)
            .putString(VPN_ROLE, role)
            .putString(VPN_SECRET, secret)
            .apply()
    }

    fun clearVpn(context: Context) {
        preferences(context).edit()
            .remove(PAIRING_HASH)
            .remove(VPN_ROLE)
            .remove(VPN_SECRET)
            .apply()
    }

    fun loadVpn(context: Context): VpnConfig? {
        val preferences = preferences(context)
        val pairingHash = preferences.getString(PAIRING_HASH, null) ?: return null
        val role = preferences.getString(VPN_ROLE, null) ?: return null
        val secret = preferences.getString(VPN_SECRET, null) ?: return null
        if (pairingHash.isBlank() || secret.isBlank() || role !in setOf("server", "client")) return null
        return VpnConfig(pairingHash, role, secret)
    }

    fun loadWifiSsid(context: Context): String? =
        preferences(context).getString(WIFI_SSID, null)?.takeIf(String::isNotBlank)

    private fun preferences(context: Context) =
        context.getSharedPreferences(PREFERENCES, Context.MODE_PRIVATE)
}
