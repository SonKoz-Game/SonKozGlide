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

    // Whether the user wants the tunnel, set on the main thread. Everything
    // else that changes is touched on the lifecycle thread alone.
    @Volatile private var wanted = false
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
        private const val PREFS = "glide"
        private const val PREF_STRATEGY = "strategy"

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
                stop(startId)
                return START_NOT_STICKY
            }
            else -> start()
        }
        return START_STICKY
    }

    private fun start() {
        val running = wanted && tunnel != null
        wanted = true
        // Android demands this for every foreground start, also a repeated one.
        startForeground(NOTIFICATION_ID, buildNotification(if (running) Phase.ACIK else Phase.ACILIYOR))
        if (running) return
        GlideState.setPhase(Phase.ACILIYOR)
        lifecycle.post { bringUp() }
    }

    private fun bringUp() {
        if (!wanted || tunnel != null) return
        var tun: ParcelFileDescriptor? = null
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
            opts.strategy = preferences().getString(PREF_STRATEGY, "")

            val logger = Logger { line ->
                GlideState.setDetail(line)
                tunnel?.let { rememberStrategy(it.activeStrategy()) }
            }
            val opened = Glide.start(pfd.detachFd().toLong(), opts, logger)
            tunnel = opened
            GlideState.setStrategy(opened.activeStrategy())
            watchNetwork()
            // A stop that came meanwhile is next in line on this thread.
            if (!wanted) return
            GlideState.setPhase(Phase.ACIK)
            updateNotification(Phase.ACIK)
        } catch (e: Exception) {
            GlideState.setDetail(e.message ?: "hata")
            try {
                tun?.close()
            } catch (_: Exception) {
            }
            takeDown()
            wanted = false
            GlideState.setPhase(Phase.HATA)
            stopForeground(STOP_FOREGROUND_REMOVE)
            stopSelf()
        }
    }

    private fun preferences() = getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    // The next start then begins with the strategy that worked last.
    private fun rememberStrategy(id: String) {
        if (id == GlideState.strategy.value) return
        GlideState.setStrategy(id)
        preferences().edit().putString(PREF_STRATEGY, id).apply()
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
        val manager = getSystemService(ConnectivityManager::class.java)
        network = manager.activeNetwork
        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(available: Network) {
                lifecycle.post {
                    if (network != available) {
                        network = available
                        tunnel?.networkChanged()
                    }
                }
            }

            override fun onLost(lost: Network) {
                lifecycle.post { if (network == lost) network = null }
            }
        }
        manager.registerDefaultNetworkCallback(callback)
        networkCallback = callback
    }

    private fun unwatchNetwork() {
        networkCallback?.let { getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(it) }
        networkCallback = null
        network = null
    }

    private fun stop(startId: Int? = null) {
        wanted = false
        if (GlideState.phase.value == Phase.ACIK || GlideState.phase.value == Phase.ACILIYOR) {
            GlideState.setPhase(Phase.KAPANIYOR)
            updateNotification(Phase.KAPANIYOR)
        }
        lifecycle.post {
            takeDown()
            if (wanted) return@post // started again meanwhile
            stopForeground(STOP_FOREGROUND_REMOVE)
            GlideState.setPhase(Phase.KAPALI)
            if (startId == null) stopSelf() else stopSelf(startId)
        }
    }

    // The core owns the TUN descriptor and closes it.
    private fun takeDown() {
        unwatchNetwork()
        val t = tunnel
        tunnel = null
        t?.stop()
    }

    override fun onRevoke() {
        stop()
    }

    override fun onDestroy() {
        wanted = false
        lifecycle.post { takeDown() }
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
