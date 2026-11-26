package com.shiva2232.orbitx.headless

import android.app.Activity
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log
import com.shiva2232.orbitx.HomeVpnService
import com.shiva2232.orbitx.OrbitxConfigStore
import com.shiva2232.orbitx.StartForegroundServiceApi26
import com.shiva2232.orbitx.VpnBridge
import android.os.Build

class VpnControlReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            ACTION_START -> {
                val pairingHash = intent.getStringExtra(HomeVpnService.EXTRA_PAIRING_HASH).orEmpty()
                val role = intent.getStringExtra(HomeVpnService.EXTRA_ROLE).orEmpty()
                val secret = intent.getStringExtra(HomeVpnService.EXTRA_SECRET).orEmpty()
                if (pairingHash.isBlank() || secret.isBlank() || role !in setOf("server", "client")) {
                    finishWithError("pairingHash, role (server/client), and presharedSecret are required")
                    return
                }
                OrbitxConfigStore.saveVpn(context, pairingHash, role, secret)
                val activityIntent = Intent(context, VpnPermissionActivity::class.java)
                    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                    .putExtra(HomeVpnService.EXTRA_PAIRING_HASH, pairingHash)
                    .putExtra(HomeVpnService.EXTRA_ROLE, role)
                    .putExtra(HomeVpnService.EXTRA_SECRET, secret)
                context.startActivity(activityIntent)
                setResultCode(Activity.RESULT_OK)
                setResultData("OK: VPN permission activity launched.")
            }
            ACTION_STOP -> {
                OrbitxConfigStore.clearVpn(context)
                val serviceIntent =
                    Intent(context, HomeVpnService::class.java).setAction(HomeVpnService.ACTION_STOP)
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    StartForegroundServiceApi26.start(context, serviceIntent)
                } else {
                    context.startService(serviceIntent)
                }
                setResultCode(Activity.RESULT_OK)
                setResultData("OK: VPN stopping.")
            }
            ACTION_STATUS -> {
                val status = VpnBridge.getStatusJSON().orEmpty()
                setResultCode(Activity.RESULT_OK)
                setResultData(status)
            }
            else -> Log.w(TAG, "Ignoring unknown action ${intent.action}")
        }
    }

    private fun finishWithError(message: String) {
        setResultCode(Activity.RESULT_CANCELED)
        setResultData("ERROR: $message")
    }

    private companion object {
        const val ACTION_START = "com.shiva2232.orbitx.headless.VPN_START"
        const val ACTION_STOP = "com.shiva2232.orbitx.headless.VPN_STOP"
        const val ACTION_STATUS = "com.shiva2232.orbitx.headless.VPN_STATUS"
        const val TAG = "OrbitXHeadlessVpn"
    }
}
