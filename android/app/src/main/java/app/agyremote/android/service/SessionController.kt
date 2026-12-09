package app.agyremote.android.service

import android.content.Context
import android.content.Intent
import androidx.core.content.ContextCompat
import app.agyremote.android.auth.ActiveClientSession
import app.agyremote.android.auth.PairingClient
import app.agyremote.android.net.E2eeWebSocketClient
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

interface ForegroundServiceController {
    fun start()
    fun stop()
}

object NoOpForegroundServiceController : ForegroundServiceController {
    override fun start() = Unit
    override fun stop() = Unit
}

class AndroidForegroundServiceController(
    private val context: Context
) : ForegroundServiceController {
    private val appContext = context.applicationContext

    override fun start() {
        val intent = Intent(appContext, AgyForegroundService::class.java)
            .setAction(AgyForegroundService.ACTION_START)
        ContextCompat.startForegroundService(appContext, intent)
    }

    override fun stop() {
        appContext.stopService(Intent(appContext, AgyForegroundService::class.java))
    }
}

class SessionController(
    private val pairingClient: PairingClient,
    val wsClient: E2eeWebSocketClient,
    private val serviceController: ForegroundServiceController,
    private val scope: CoroutineScope
) {
    private val _uiLocked = MutableStateFlow(true)
    val uiLocked: StateFlow<Boolean> = _uiLocked.asStateFlow()

    private val _autoLockMinutes = MutableStateFlow(DEFAULT_AUTO_LOCK_MINUTES)
    val autoLockMinutes: StateFlow<Int> = _autoLockMinutes.asStateFlow()

    private val _foregroundServiceEnabled = MutableStateFlow(true)
    val foregroundServiceEnabled: StateFlow<Boolean> = _foregroundServiceEnabled.asStateFlow()

    private val _activeSession = MutableStateFlow<ActiveClientSession?>(null)
    val activeSession: StateFlow<ActiveClientSession?> = _activeSession.asStateFlow()

    private var autoLockJob: Job? = null
    private val sessionMutex = Mutex()

    init {
        wsClient.onSessionInvalidated = {
            scope.launch {
                handleSessionInvalidated()
            }
        }
    }

    fun setAutoLockMinutes(minutes: Int) {
        require(minutes == AUTO_LOCK_OFF || minutes >= 0) { "Otomatik kilit süresi geçersiz: $minutes" }
        _autoLockMinutes.value = minutes
        if (minutes == AUTO_LOCK_OFF) {
            autoLockJob?.cancel()
            autoLockJob = null
        }
    }

    fun setForegroundServiceEnabled(enabled: Boolean) {
        _foregroundServiceEnabled.value = enabled
        if (!enabled) {
            serviceController.stop()
        } else if (_activeSession.value != null) {
            serviceController.start()
        }
    }

    suspend fun onLoginSuccess(session: ActiveClientSession) {
        sessionMutex.withLock {
            autoLockJob?.cancel()
            _activeSession.value = session
            _uiLocked.value = false
            wsClient.connect(session)
            if (_foregroundServiceEnabled.value) {
                serviceController.start()
            }
        }
    }

    fun unlockUi(): Boolean {
        val session = wsClient.currentSession ?: _activeSession.value ?: return false
        if (session.isExpired()) {
            scope.launch { disconnectAndLock(revokeCookie = false) }
            return false
        }
        autoLockJob?.cancel()
        _uiLocked.value = false
        return true
    }

    suspend fun lockUi() {
        val shouldDisconnect = sessionMutex.withLock {
            autoLockJob?.cancel()
            if (_foregroundServiceEnabled.value) {
                _uiLocked.value = true
                false
            } else {
                true
            }
        }
        if (shouldDisconnect) {
            disconnectAndLock(revokeCookie = false)
        }
    }

    suspend fun disconnectAndLock(revokeCookie: Boolean = true) {
        sessionMutex.withLock {
            autoLockJob?.cancel()
            val sess = wsClient.currentSession ?: _activeSession.value
            wsClient.disconnect()
            if (sess != null) {
                pairingClient.logout(sess, revokeCookie = revokeCookie)
            } else if (revokeCookie) {
                pairingClient.clearSavedSessionCookie()
            }
            _activeSession.value = null
            serviceController.stop()
            _uiLocked.value = true
        }
    }

    private suspend fun handleSessionInvalidated() {
        sessionMutex.withLock {
            if (wsClient.currentSession == null) {
                autoLockJob?.cancel()
                _activeSession.value?.wipe()
                _activeSession.value = null
                serviceController.stop()
                _uiLocked.value = true
            }
        }
    }

    fun onAppBackgrounded() {
        if (_activeSession.value == null) return
        val minutes = _autoLockMinutes.value
        autoLockJob?.cancel()
        if (minutes == AUTO_LOCK_OFF) {
            autoLockJob = null
            return
        }
        autoLockJob = scope.launch {
            if (minutes > 0) {
                delay(minutes * 60_000L)
            }
            lockUi()
        }
    }

    fun onAppForegrounded() {
        autoLockJob?.cancel()
        autoLockJob = null
    }

    companion object {
        const val AUTO_LOCK_OFF = -1
        const val DEFAULT_AUTO_LOCK_MINUTES = AUTO_LOCK_OFF
    }
}
