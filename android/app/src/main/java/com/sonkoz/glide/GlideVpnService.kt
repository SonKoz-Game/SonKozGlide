package com.sonkoz.glide

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.ConnectivityManager
import android.net.Network
import android.net.VpnService
import android.os.Build
import android.os.HandlerThread
import android.os.ParcelFileDescriptor
import glide.Glide
import glide.Logger
import glide.Options
import glide.Tunnel
import java.util.TimeZone

class GlideVpnService : VpnService() {

    private var tun: ParcelFileDescriptor? = null
    @Volatile private var tunnel: Tunnel? = null
    private val worker = HandlerThread("glide-lifecycle").apply { start() }
    private val lifecycle by lazy { android.os.Handler(worker.looper) }
    private var networkCallback: ConnectivityManager.NetworkCallback? = null
    private var network: Network? = null

    companion object {
        const val ACTION_START = "com.sonkoz.glide.START"
        const val ACTION_STOP = "com.sonkoz.glide.STOP"
        private const val CHANNEL_ID = "glide_vpn"
        private const val NOTIFICATION_ID = 1

        private const val DNS_V4 = "10.111.0.53"
        private const val DNS_V6 = "fd00:5100:6b6f::53"
        private const val ADDR_V4 = "10.111.0.1"
        private const val ADDR_V6 = "fd00:5100:6b6f::1"
        private const val MTU = 1500

        // Only these go through the tunnel; everything else stays direct and
        // at full speed. Keep in step with <queries> in the manifest.
        private val TUNNELLED_APPS = listOf(
            "com.discord",
            "com.roblox.client",
            "com.vkontakte.android",
            "com.android.chrome",
            "com.sec.android.app.sbrowser",
            "org.mozilla.firefox",
            "com.microsoft.emmx",
            "com.opera.browser",
            "com.opera.gx",
            "com.brave.browser",
            "com.mi.globalbrowser",
        )
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                stop()
                return START_NOT_STICKY
            }
            else -> start()
        }
        return START_STICKY
    }

    private fun start() {
        if (tunnel != null) return
        GlideState.setPhase(Phase.ACILIYOR)
        startForeground(NOTIFICATION_ID, buildNotification(Phase.ACILIYOR))
        lifecycle.post { bringUp() }
    }

    private fun bringUp() {
        try {
            applyLocalZone()
            val builder = Builder()
                .setSession(getString(R.string.app_name))
                .setMtu(MTU)
                .addAddress(ADDR_V4, 32)
                .addAddress(ADDR_V6, 128)
                .addRoute("0.0.0.0", 0)
                .addRoute("::", 0)
                .addDnsServer(DNS_V4)
                .addDnsServer(DNS_V6)
            selectApps(builder)
            // A VPN counts as metered unless told otherwise, which makes apps
            // hold back background sync and downloads.
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) builder.setMetered(false)
            val pfd = builder.establish() ?: throw IllegalStateException("tun yok")
            tun = pfd

            val opts = Options()
            opts.mtu = MTU.toLong()
            opts.dnsV4 = DNS_V4
            opts.dnsV6 = DNS_V6
            opts.verifyOnStart = true

            val logger = Logger { line ->
                GlideState.setDetail(line)
                tunnel?.let { GlideState.setStrategy(it.activeStrategy()) }
            }
            tunnel = Glide.start(pfd.detachFd().toLong(), opts, logger)
            GlideState.setStrategy(tunnel?.activeStrategy() ?: "")
            GlideState.setPhase(Phase.ACIK)
            updateNotification(Phase.ACIK)
            watchNetwork()
        } catch (e: Exception) {
            GlideState.setDetail(e.message ?: "hata")
            tunnel = null
            closeTun()
            GlideState.setPhase(Phase.HATA)
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    private fun selectApps(builder: Builder) {
        var added = 0
        for (app in TUNNELLED_APPS) {
            try {
                builder.addAllowedApplication(app)
                added++
            } catch (_: PackageManager.NameNotFoundException) {
            }
        }
        // None installed: tunnel everything except this app. The two lists
        // cannot be mixed, and an allow list already leaves this app out.
        if (added == 0) builder.addDisallowedApplication(packageName)
    }

    // This app is outside the tunnel, so its default network is the real one.
    private fun watchNetwork() {
        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(available: Network) {
                val previous = network
                network = available
                if (previous != null && previous != available) tunnel?.networkChanged()
            }
        }
        val manager = getSystemService(ConnectivityManager::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            manager.registerDefaultNetworkCallback(callback, lifecycle)
        } else {
            manager.registerDefaultNetworkCallback(callback)
        }
        networkCallback = callback
    }

    private fun unwatchNetwork() {
        networkCallback?.let { getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(it) }
        networkCallback = null
        network = null
    }

    private fun stop() {
        unwatchNetwork()
        if (tunnel == null && tun == null) {
            GlideState.setPhase(Phase.KAPALI)
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
            return
        }
        GlideState.setPhase(Phase.KAPANIYOR)
        updateNotification(Phase.KAPANIYOR)
        val t = tunnel
        tunnel = null
        lifecycle.post {
            t?.stop()
            closeTun()
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
            GlideState.setPhase(Phase.KAPALI)
        }
    }

    private fun closeTun() {
        try {
            tun?.close()
        } catch (_: Exception) {
        }
        tun = null
    }

    override fun onRevoke() {
        stop()
    }

    override fun onDestroy() {
        unwatchNetwork()
        val t = tunnel
        tunnel = null
        t?.stop()
        closeTun()
        worker.quitSafely()
        super.onDestroy()
    }

    private fun applyLocalZone() {
        try {
            val tz = TimeZone.getDefault()
            val offset = tz.getOffset(System.currentTimeMillis()) / 1000
            Glide.setLocalZone(tz.id, offset.toLong())
        } catch (_: Exception) {
        }
    }

    private fun updateNotification(phase: Phase) {
        val manager = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.notify(NOTIFICATION_ID, buildNotification(phase))
    }

    private fun buildNotification(phase: Phase): Notification {
        val manager = getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val channel = NotificationChannel(CHANNEL_ID, getString(R.string.app_name), NotificationManager.IMPORTANCE_LOW)
            channel.setShowBadge(false)
            manager.createNotificationChannel(channel)
        }
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
        )
        val builder = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            Notification.Builder(this, CHANNEL_ID)
        } else {
            @Suppress("DEPRECATION")
            Notification.Builder(this)
        }
        val text = when (phase) {
            Phase.ACILIYOR -> getString(R.string.status_opening)
            Phase.KAPANIYOR -> getString(R.string.status_closing)
            else -> getString(R.string.notif_active)
        }
        builder
            .setContentTitle(getString(R.string.app_name))
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_status)
            .setContentIntent(open)
            .setOngoing(true)
        if (phase == Phase.ACIK) {
            val stopIntent = PendingIntent.getService(
                this, 1,
                Intent(this, GlideVpnService::class.java).setAction(ACTION_STOP),
                PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT
            )
            builder.addAction(
                Notification.Action.Builder(
                    null, getString(R.string.notif_stop), stopIntent
                ).build()
            )
        }
        return builder.build()
    }
}
