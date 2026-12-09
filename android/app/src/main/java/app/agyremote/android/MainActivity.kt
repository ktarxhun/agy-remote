package app.agyremote.android

import android.Manifest
import android.app.Application
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.viewModels
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import androidx.core.content.ContextCompat
import androidx.credentials.exceptions.GetCredentialCancellationException
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewModelScope
import app.agyremote.android.auth.CookieMissingException
import app.agyremote.android.auth.CookieRejectedException
import app.agyremote.android.auth.PairingClient
import app.agyremote.android.auth.PasskeyManager
import app.agyremote.android.crypto.KeyStoreVault
import app.agyremote.android.net.DesktopConversation
import app.agyremote.android.net.E2eeWebSocketClient
import app.agyremote.android.service.AndroidForegroundServiceController
import app.agyremote.android.service.AppPreferences
import app.agyremote.android.service.SessionController
import app.agyremote.android.service.SessionRuntime
import app.agyremote.android.ui.chat.ChatViewModel
import app.agyremote.android.ui.chat.CodeWorkspaceScreen
import app.agyremote.android.ui.chat.E2eeChatRpcTransport
import app.agyremote.android.ui.chat.InlineDiffData
import app.agyremote.android.ui.desktop.DesktopMonitorScreen
import app.agyremote.android.ui.diff.DiffScreen
import app.agyremote.android.ui.lock.LockAndPairScreen
import app.agyremote.android.ui.quota.QuotaBottomSheet
import app.agyremote.android.ui.quota.QuotaViewModel
import app.agyremote.android.ui.session.NewSessionSheet
import app.agyremote.android.ui.settings.SettingsScreen
import app.agyremote.android.ui.theme.AgyTheme
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit

/**
 * Retained application-level runtime graph for AgyRemote so WebSocket connections,
 * E2EE session keys, vault access, and preferences survive configuration changes.
 */
class AgyAppViewModel(application: Application) : AndroidViewModel(application) {
    val prefs = AppPreferences(application)
    val vault = KeyStoreVault(application)

    private val wsHttpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.SECONDS)
        .pingInterval(25, TimeUnit.SECONDS)
        .build()

    val authHttpClient: OkHttpClient = wsHttpClient.newBuilder()
        .readTimeout(20, TimeUnit.SECONDS)
        .callTimeout(30, TimeUnit.SECONDS)
        .build()

    val passkeyManager = PasskeyManager(application)
    val pairingClient = PairingClient(
        http = authHttpClient,
        vault = vault,
        passkeyManager = passkeyManager,
    )
    val wsClient = E2eeWebSocketClient(
        http = wsHttpClient,
        pairingClient = pairingClient,
        scope = viewModelScope,
    )
    val sessionController = SessionController(
        pairingClient = pairingClient,
        wsClient = wsClient,
        serviceController = AndroidForegroundServiceController(application),
        scope = viewModelScope,
    )
    val transport = E2eeChatRpcTransport(wsClient)

    init {
        SessionRuntime.controller = sessionController
        sessionController.setAutoLockMinutes(prefs.autoLockMinutes)
        sessionController.setForegroundServiceEnabled(prefs.foregroundServiceEnabled)
    }

    override fun onCleared() {
        if (SessionRuntime.controller === sessionController) {
            SessionRuntime.controller = null
        }
        super.onCleared()
    }
}

private sealed interface AppRoute {
    data object Workspace : AppRoute
    data class Diff(val inlineDiff: InlineDiffData? = null) : AppRoute
    data class DesktopMonitor(val conversation: DesktopConversation) : AppRoute
    data object Settings : AppRoute
}

class MainActivity : ComponentActivity() {

    private val appVm: AgyAppViewModel by viewModels()

    private val chatViewModel: ChatViewModel by viewModels {
        object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <T : ViewModel> create(modelClass: Class<T>): T {
                return ChatViewModel(transport = appVm.transport) as T
            }
        }
    }

    private val quotaViewModel: QuotaViewModel by viewModels {
        object : ViewModelProvider.Factory {
            @Suppress("UNCHECKED_CAST")
            override fun <T : ViewModel> create(modelClass: Class<T>): T {
                return QuotaViewModel(
                    transport = appVm.transport,
                    initialMaskEmails = appVm.prefs.maskEmails,
                    onMaskEmailsChanged = { masked -> appVm.prefs.setMaskEmails(masked) },
                ) as T
            }
        }
    }

    private val userInteractionTick = mutableIntStateOf(0)

    override fun onUserInteraction() {
        super.onUserInteraction()
        userInteractionTick.intValue++
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()

        setContent {
            val prefsState by appVm.prefs.state.collectAsStateWithLifecycle()
            AgyTheme(themeMode = prefsState.themeMode) {
                AgyRemoteRoot(
                    activity = this,
                    appVm = appVm,
                    chatViewModel = chatViewModel,
                    quotaViewModel = quotaViewModel,
                    interactionTick = userInteractionTick.intValue,
                )
            }
        }
    }
}

@Composable
private fun AgyRemoteRoot(
    activity: ComponentActivity,
    appVm: AgyAppViewModel,
    chatViewModel: ChatViewModel,
    quotaViewModel: QuotaViewModel,
    interactionTick: Int,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    val prefsState by appVm.prefs.state.collectAsStateWithLifecycle()
    val uiLocked by appVm.sessionController.uiLocked.collectAsStateWithLifecycle()
    val activeSession by appVm.sessionController.activeSession.collectAsStateWithLifecycle()
    val chatState by chatViewModel.uiState.collectAsStateWithLifecycle()

    var isPaired by remember { mutableStateOf(appVm.vault.isPaired()) }
    var pairedIdentity by remember { mutableStateOf(appVm.vault.loadPairedIdentity()) }
    var hasSavedCookie by remember { mutableStateOf(appVm.pairingClient.hasSavedSessionCookie()) }
    var isUnlockBusy by remember { mutableStateOf(false) }
    var isAutoUnlocking by remember { mutableStateOf(false) }
    var manualLocked by remember { mutableStateOf(false) }
    var cookieAutoAttempted by remember { mutableStateOf(false) }
    var lockError by remember { mutableStateOf<String?>(null) }

    var currentRoute by remember { mutableStateOf<AppRoute>(AppRoute.Workspace) }
    var showQuotaSheet by remember { mutableStateOf(false) }
    var showNewSessionSheet by remember { mutableStateOf(false) }
    var newSessionPreselectedPath by remember { mutableStateOf<String?>(null) }
    var askedNotificationPermission by remember { mutableStateOf(false) }

    val notificationPermissionLauncher = rememberLauncherForActivityResult(
        contract = ActivityResultContracts.RequestPermission(),
    ) { _ ->
        // Foreground service works either way; permission only governs notification visibility.
    }

    fun requestNotificationsIfNeeded() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            val granted = ContextCompat.checkSelfPermission(
                context,
                Manifest.permission.POST_NOTIFICATIONS,
            ) == PackageManager.PERMISSION_GRANTED
            if (!granted) {
                notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
        }
    }

    // Observe process lifecycle for background auto-lock
    DisposableEffect(appVm.sessionController) {
        val observer = object : DefaultLifecycleObserver {
            override fun onStart(owner: LifecycleOwner) {
                appVm.sessionController.onAppForegrounded()
            }

            override fun onStop(owner: LifecycleOwner) {
                appVm.sessionController.onAppBackgrounded()
            }
        }
        val lifecycle = ProcessLifecycleOwner.get().lifecycle
        lifecycle.addObserver(observer)
        onDispose {
            lifecycle.removeObserver(observer)
        }
    }

    // Foreground inactivity auto-lock timer
    LaunchedEffect(uiLocked, prefsState.autoLockMinutes, interactionTick) {
        if (!uiLocked &&
            prefsState.autoLockMinutes != SessionController.AUTO_LOCK_OFF &&
            prefsState.autoLockMinutes > 0
        ) {
            delay(prefsState.autoLockMinutes * 60_000L)
            appVm.sessionController.lockUi()
        }
    }

    LaunchedEffect(uiLocked) {
        hasSavedCookie = appVm.pairingClient.hasSavedSessionCookie()
        if (!uiLocked) {
            cookieAutoAttempted = false
        }
    }

    // Keep QuotaViewModel synchronized with latest snapshot from ChatViewModel
    LaunchedEffect(chatState.swapSnapshot) {
        chatState.swapSnapshot?.let { quotaViewModel.applySnapshot(it) }
    }

    // Ask notification permission once after first unlock when foreground service is enabled
    LaunchedEffect(uiLocked, prefsState.foregroundServiceEnabled) {
        if (!uiLocked && prefsState.foregroundServiceEnabled && !askedNotificationPermission) {
            askedNotificationPermission = true
            requestNotificationsIfNeeded()
        }
    }

    fun performCookieUnlock(isAuto: Boolean = false) {
        if (isUnlockBusy || isAutoUnlocking) return
        scope.launch {
            if (isAuto) {
                isAutoUnlocking = true
            } else {
                isUnlockBusy = true
            }
            lockError = null
            try {
                val previousSession = appVm.wsClient.currentSession
                    ?: appVm.sessionController.activeSession.value
                val res = appVm.pairingClient.loginWithCookie()
                res.onSuccess { newSession ->
                    appVm.sessionController.onLoginSuccess(newSession)
                    if (previousSession != null && previousSession.sid != newSession.sid) {
                        try {
                            appVm.pairingClient.logout(previousSession, revokeCookie = false)
                        } catch (ce: CancellationException) {
                            throw ce
                        } catch (_: Throwable) {
                            // Best-effort server revocation; keys are wiped in finally.
                        } finally {
                            previousSession.wipe()
                        }
                    }
                    manualLocked = false
                    hasSavedCookie = appVm.pairingClient.hasSavedSessionCookie()
                    currentRoute = AppRoute.Workspace
                }.onFailure { err ->
                    hasSavedCookie = appVm.pairingClient.hasSavedSessionCookie()
                    lockError = when (err) {
                        is CookieRejectedException, is CookieMissingException ->
                            "Oturum süresi doldu. Passkey ile giriş yapın."
                        else ->
                            err.message ?: "Kayıtlı oturum ile bağlanılamadı"
                    }
                }
            } finally {
                isAutoUnlocking = false
                isUnlockBusy = false
            }
        }
    }

    fun performPasskeyUnlock() {
        if (isUnlockBusy || isAutoUnlocking) return
        scope.launch {
            isUnlockBusy = true
            lockError = null
            try {
                val previousSession = appVm.wsClient.currentSession
                    ?: appVm.sessionController.activeSession.value
                val res = appVm.pairingClient.login(activity)
                res.onSuccess { newSession ->
                    appVm.sessionController.onLoginSuccess(newSession)
                    if (previousSession != null && previousSession.sid != newSession.sid) {
                        try {
                            appVm.pairingClient.logout(previousSession, revokeCookie = false)
                        } catch (ce: CancellationException) {
                            throw ce
                        } catch (_: Throwable) {
                            // Best-effort server revocation; keys are wiped in finally.
                        } finally {
                            previousSession.wipe()
                        }
                    }
                    manualLocked = false
                    hasSavedCookie = appVm.pairingClient.hasSavedSessionCookie()
                    currentRoute = AppRoute.Workspace
                }.onFailure { err ->
                    if (err !is GetCredentialCancellationException) {
                        lockError = err.message ?: "Passkey doğrulaması başarısız oldu"
                    }
                }
            } finally {
                isUnlockBusy = false
            }
        }
    }

    LaunchedEffect(isPaired, uiLocked, manualLocked, activeSession?.sid) {
        val liveSession = activeSession
        val hasLiveUnexpiredSession = liveSession != null && !liveSession.isExpired()
        if (
            isPaired &&
            uiLocked &&
            !manualLocked &&
            !cookieAutoAttempted &&
            !hasLiveUnexpiredSession &&
            appVm.pairingClient.hasSavedSessionCookie()
        ) {
            cookieAutoAttempted = true
            performCookieUnlock(isAuto = true)
        }
    }

    if (uiLocked || !isPaired) {
        val liveSession = activeSession
        val hasLiveUnexpiredSession = liveSession != null && !liveSession.isExpired()
        LockAndPairScreen(
            isPaired = isPaired,
            pairedHost = pairedIdentity?.host,
            pairingClient = appVm.pairingClient,
            isBusy = isUnlockBusy,
            errorMessage = lockError,
            onPairedSuccess = {
                isPaired = appVm.vault.isPaired()
                pairedIdentity = appVm.vault.loadPairedIdentity()
                hasSavedCookie = appVm.pairingClient.hasSavedSessionCookie()
                lockError = null
                performPasskeyUnlock()
            },
            onUnlockClick = { performPasskeyUnlock() },
            onResetPairing = {
                scope.launch {
                    appVm.sessionController.disconnectAndLock(revokeCookie = true)
                    appVm.vault.wipeAll()
                    isPaired = false
                    pairedIdentity = null
                    hasSavedCookie = false
                    manualLocked = false
                    cookieAutoAttempted = false
                    lockError = null
                    currentRoute = AppRoute.Workspace
                }
            },
            onDismissError = { lockError = null },
            isAutoConnecting = isAutoUnlocking,
            hasSavedCookie = hasSavedCookie && !hasLiveUnexpiredSession,
            onRetryCookieClick = { performCookieUnlock(isAuto = false) },
        )
        return
    }

    BackHandler(enabled = currentRoute != AppRoute.Workspace) {
        currentRoute = AppRoute.Workspace
    }

    when (val route = currentRoute) {
        AppRoute.Workspace -> {
            CodeWorkspaceScreen(
                viewModel = chatViewModel,
                onOpenNewSessionSheet = {
                    newSessionPreselectedPath = chatState.activeProject?.path
                        ?: chatState.activeThread?.projectPath
                    showNewSessionSheet = true
                },
                onOpenQuotaSheet = { showQuotaSheet = true },
                onOpenDiffScreen = { currentRoute = AppRoute.Diff(inlineDiff = null) },
                onViewFullDiff = { inline -> currentRoute = AppRoute.Diff(inlineDiff = inline) },
                onSelectDesktopConversation = { conv ->
                    currentRoute = AppRoute.DesktopMonitor(conversation = conv)
                },
                onOpenSettings = { currentRoute = AppRoute.Settings },
                onLock = {
                    scope.launch {
                        manualLocked = true
                        appVm.sessionController.lockUi()
                    }
                },
            )
        }

        is AppRoute.Diff -> {
            val activeProjectPath = chatState.activeThread?.projectPath?.takeIf { it.isNotBlank() }
                ?: chatState.activeProject?.path
                ?: chatState.projects.firstOrNull()?.path
                ?: ""
            DiffScreen(
                projectPath = activeProjectPath,
                transport = appVm.transport,
                initialInlineDiff = route.inlineDiff,
                onBack = { currentRoute = AppRoute.Workspace },
            )
        }

        is AppRoute.DesktopMonitor -> {
            DesktopMonitorScreen(
                conversation = route.conversation,
                transport = appVm.transport,
                onBack = { currentRoute = AppRoute.Workspace },
                onOpenNewAgySession = {
                    newSessionPreselectedPath = chatState.activeProject?.path
                        ?: chatState.projects.firstOrNull()?.path
                    currentRoute = AppRoute.Workspace
                    showNewSessionSheet = true
                },
            )
        }

        AppRoute.Settings -> {
            SettingsScreen(
                prefs = prefsState,
                pairedHost = pairedIdentity?.host,
                deviceId = pairedIdentity?.deviceId,
                serverPublicKey = pairedIdentity?.serverPub,
                onAutoLockMinutesChange = { minutes ->
                    appVm.prefs.setAutoLockMinutes(minutes)
                    appVm.sessionController.setAutoLockMinutes(minutes)
                },
                onForegroundServiceToggle = { enabled ->
                    appVm.prefs.setForegroundServiceEnabled(enabled)
                    appVm.sessionController.setForegroundServiceEnabled(enabled)
                    if (enabled) {
                        requestNotificationsIfNeeded()
                    }
                },
                onNotifyTurnDoneToggle = appVm.prefs::setNotifyTurnDone,
                onNotifyApprovalToggle = appVm.prefs::setNotifyApproval,
                onNotifyAccountSwapToggle = appVm.prefs::setNotifyAccountSwap,
                onNotifyDesktopFinishedToggle = appVm.prefs::setNotifyDesktopFinished,
                onThemeModeChange = appVm.prefs::setThemeMode,
                onLockAndDisconnect = {
                    scope.launch {
                        manualLocked = true
                        appVm.sessionController.disconnectAndLock(revokeCookie = true)
                        hasSavedCookie = appVm.pairingClient.hasSavedSessionCookie()
                        currentRoute = AppRoute.Workspace
                    }
                },
                onUnpairConfirmed = {
                    scope.launch {
                        appVm.sessionController.disconnectAndLock(revokeCookie = true)
                        appVm.vault.wipeAll()
                        isPaired = false
                        pairedIdentity = null
                        hasSavedCookie = false
                        manualLocked = false
                        cookieAutoAttempted = false
                        currentRoute = AppRoute.Workspace
                    }
                },
                onBack = { currentRoute = AppRoute.Workspace },
            )
        }
    }

    if (showQuotaSheet) {
        QuotaBottomSheet(
            viewModel = quotaViewModel,
            onDismiss = { showQuotaSheet = false },
        )
    }

    if (showNewSessionSheet) {
        NewSessionSheet(
            transport = appVm.transport,
            cachedProjects = chatState.projects,
            modelOptions = chatState.modelOptions,
            effortOptions = chatState.effortOptions,
            modeOptions = chatState.modeOptions,
            initialModel = chatState.selectedModel,
            initialEffort = chatState.selectedEffort,
            initialMode = chatState.selectedMode,
            preselectedProjectPath = newSessionPreselectedPath,
            onDismiss = { showNewSessionSheet = false },
            onStartSession = { path, model, effort, mode ->
                showNewSessionSheet = false
                chatViewModel.createSession(
                    projectPath = path,
                    model = model,
                    effort = effort,
                    mode = mode,
                )
            },
        )
    }
}
