package com.shiva2232.orbitx.headless

import android.app.Activity
import android.content.Intent
import android.net.VpnService
import android.os.Bundle
import com.shiva2232.orbitx.HomeVpnService
import com.shiva2232.orbitx.StartForegroundServiceApi26
import android.os.Build

class VpnPermissionActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val prepareIntent = VpnService.prepare(this)
        if (prepareIntent == null) {
            startVpnService()
        } else {
            startActivityForResult(prepareIntent, REQUEST_VPN_PERMISSION)
        }
    }

    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        if (requestCode == REQUEST_VPN_PERMISSION && resultCode == RESULT_OK) {
            startVpnService()
        } else {
            finish()
        }
    }

    private fun startVpnService() {
        val serviceIntent = Intent(this, HomeVpnService::class.java)
            .setAction(HomeVpnService.ACTION_START)
            .putExtra(HomeVpnService.EXTRA_PAIRING_HASH, intent.getStringExtra(HomeVpnService.EXTRA_PAIRING_HASH))
            .putExtra(HomeVpnService.EXTRA_ROLE, intent.getStringExtra(HomeVpnService.EXTRA_ROLE))
            .putExtra(HomeVpnService.EXTRA_SECRET, intent.getStringExtra(HomeVpnService.EXTRA_SECRET))
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            StartForegroundServiceApi26.start(this, serviceIntent)
        } else {
            startService(serviceIntent)
        }
        finish()
    }

    private companion object {
        const val REQUEST_VPN_PERMISSION = 24
    }
}
