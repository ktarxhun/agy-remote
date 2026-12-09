package app.agyremote.android.service

import android.app.NotificationManager
import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import app.agyremote.android.net.AcpEventKind
import app.agyremote.android.net.RpcEvent
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.time.Duration
import java.time.Instant
import java.util.concurrent.atomic.AtomicInteger

object SessionRuntime {
    @Volatile
    var controller: SessionController? = null
}

class AgyForegroundService : Service() {

    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.Default)
    private var observerJob: Job? = null
    private var ttlWatcherJob: Job? = null
    private val eventNotificationSeq = AtomicInteger(2000)
    @Volatile
    private var lastActiveAccountEmail: String? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        NotificationHelper.createChannels(this)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val controller = SessionRuntime.controller
        val outcome = evaluateStart(intent?.action, controller)
        val isLocked = controller?.uiLocked?.value ?: true
        val notification = NotificationHelper.buildForegroundNotification(this, isLocked = isLocked)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                NotificationHelper.FOREGROUND_NOTIFICATION_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC
            )
        } else {
            startForeground(NotificationHelper.FOREGROUND_NOTIFICATION_ID, notification)
        }

        when (outcome.action) {
            StartAction.DISCONNECT -> {
                serviceScope.launch {
                    SessionRuntime.controller?.disconnectAndLock(revokeCookie = false)
                    stopForeground(STOP_FOREGROUND_REMOVE)
                    stopSelf()
                }
            }
            StartAction.STOP_MISSING_SESSION -> {
                stopForeground(STOP_FOREGROUND_REMOVE)
                stopSelf()
            }
            StartAction.RUN_ACTIVE_SESSION -> {
                if (controller != null) {
                    startObservers(controller)
                } else {
                    stopForeground(STOP_FOREGROUND_REMOVE)
                    stopSelf()
                }
            }
        }
        return outcome.startMode
    }

    private fun startObservers(controller: SessionController) {
        if (observerJob?.isActive != true) {
            observerJob = serviceScope.launch {
                launch {
                    controller.uiLocked.collect { locked ->
                        val mgr = getSystemService(NotificationManager::class.java) ?: return@collect
                        mgr.notify(
                            NotificationHelper.FOREGROUND_NOTIFICATION_ID,
                            NotificationHelper.buildForegroundNotification(this@AgyForegroundService, isLocked = locked)
                        )
                    }
                }
                launch {
                    controller.wsClient.events.collect { rpcEvent ->
                        postNotificationForEvent(rpcEvent, isLocked = controller.uiLocked.value)
                    }
                }
            }
        }

        if (ttlWatcherJob?.isActive != true) {
            ttlWatcherJob = serviceScope.launch {
                while (isActive) {
                    val sess = controller.wsClient.currentSession ?: controller.activeSession.value
                    if (sess == null || sess.isExpired()) {
                        controller.disconnectAndLock(revokeCookie = false)
                        stopForeground(STOP_FOREGROUND_REMOVE)
                        stopSelf()
                        return@launch
                    }
                    val remainingMs = Duration.between(Instant.now(), sess.expiresAt).toMillis()
                    if (remainingMs <= 0L) {
                        controller.disconnectAndLock(revokeCookie = false)
                        stopForeground(STOP_FOREGROUND_REMOVE)
                        stopSelf()
                        return@launch
                    }
                    delay(minOf(remainingMs, 30_000L))
                }
            }
        }
    }

    private fun postNotificationForEvent(rpcEvent: RpcEvent, isLocked: Boolean) {
        val kindAndDetail: Pair<String, String?>? = when (rpcEvent) {
            is RpcEvent.Acp -> when (rpcEvent.event.kind) {
                AcpEventKind.PERMISSION_REQUEST,
                AcpEventKind.QUESTION_REQUEST,
                AcpEventKind.TURN_DONE,
                AcpEventKind.TURN_ERROR,
                AcpEventKind.SWAP_NOTICE,
                AcpEventKind.SWAP_RETRY_CONFIRM -> rpcEvent.event.kind to null
                else -> null
            }
            is RpcEvent.DesktopUpdate -> {
                if (rpcEvent.update.turnFinished) "desktop_finished" to null else null
            }
            is RpcEvent.SwapUpdated -> {
                val activeEmail = rpcEvent.snapshot.activeEmail.trim()
                val prevEmail = lastActiveAccountEmail
                if (activeEmail.isNotEmpty()) {
                    lastActiveAccountEmail = activeEmail
                }
                if (!prevEmail.isNullOrEmpty() && activeEmail.isNotEmpty() && !prevEmail.equals(activeEmail, ignoreCase = true)) {
                    "swap_updated" to activeEmail
                } else {
                    null
                }
            }
            is RpcEvent.Unknown -> null
        }

        val (kind, detail) = kindAndDetail ?: return
        val prefs = AppPreferences(this)
        val shouldNotify = when (kind) {
            AcpEventKind.PERMISSION_REQUEST,
            AcpEventKind.QUESTION_REQUEST,
            AcpEventKind.SWAP_RETRY_CONFIRM -> prefs.notifyApproval
            AcpEventKind.TURN_DONE,
            AcpEventKind.TURN_ERROR -> prefs.notifyTurnDone
            AcpEventKind.SWAP_NOTICE,
            "swap_updated" -> prefs.notifyAccountSwap
            "desktop_finished" -> prefs.notifyDesktopFinished
            else -> true
        }
        if (!shouldNotify) return
        val mgr = getSystemService(NotificationManager::class.java) ?: return
        val notif = NotificationHelper.buildEventNotification(
            context = this,
            eventKind = kind,
            isLocked = isLocked,
            detail = detail
        )
        mgr.notify(eventNotificationSeq.incrementAndGet(), notif)
    }

    override fun onTimeout(startId: Int, fgsType: Int) {
        observerJob?.cancel()
        ttlWatcherJob?.cancel()
        observerJob = null
        ttlWatcherJob = null
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onDestroy() {
        observerJob?.cancel()
        ttlWatcherJob?.cancel()
        serviceScope.cancel()
        super.onDestroy()
    }

    enum class StartAction {
        DISCONNECT,
        STOP_MISSING_SESSION,
        RUN_ACTIVE_SESSION
    }

    data class StartOutcome(
        val action: StartAction,
        val startMode: Int
    )

    companion object {
        const val ACTION_START = "app.agyremote.android.action.START_SERVICE"
        const val ACTION_DISCONNECT = "app.agyremote.android.action.DISCONNECT"

        fun evaluateStart(action: String?, controller: SessionController?): StartOutcome = when {
            action == ACTION_DISCONNECT -> StartOutcome(StartAction.DISCONNECT, START_NOT_STICKY)
            controller == null -> StartOutcome(StartAction.STOP_MISSING_SESSION, START_NOT_STICKY)
            else -> StartOutcome(StartAction.RUN_ACTIVE_SESSION, START_NOT_STICKY)
        }
    }
}
