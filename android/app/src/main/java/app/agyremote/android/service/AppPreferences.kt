package app.agyremote.android.service

import android.content.Context
import app.agyremote.android.ui.theme.ThemeMode
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

data class UserPreferencesState(
    val themeMode: ThemeMode = ThemeMode.DARK,
    val autoLockMinutes: Int = SessionController.DEFAULT_AUTO_LOCK_MINUTES,
    val foregroundServiceEnabled: Boolean = true,
    val notifyTurnDone: Boolean = true,
    val notifyApproval: Boolean = true,
    val notifyAccountSwap: Boolean = true,
    val notifyDesktopFinished: Boolean = true,
    val maskEmails: Boolean = true,
)

/**
 * Persists non-secret user preferences in a dedicated SharedPreferences file
 * separate from KeyStoreVault pairing secrets.
 */
class AppPreferences(context: Context) {
    private val prefs = context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    private val _state = MutableStateFlow(readSnapshot())
    val state: StateFlow<UserPreferencesState> = _state.asStateFlow()

    val themeMode: ThemeMode get() = _state.value.themeMode
    val autoLockMinutes: Int get() = _state.value.autoLockMinutes
    val foregroundServiceEnabled: Boolean get() = _state.value.foregroundServiceEnabled
    val notifyTurnDone: Boolean get() = prefs.getBoolean(KEY_NOTIFY_TURN_DONE, true)
    val notifyApproval: Boolean get() = prefs.getBoolean(KEY_NOTIFY_APPROVAL, true)
    val notifyAccountSwap: Boolean get() = prefs.getBoolean(KEY_NOTIFY_SWAP, true)
    val notifyDesktopFinished: Boolean get() = prefs.getBoolean(KEY_NOTIFY_DESKTOP, true)
    val maskEmails: Boolean get() = prefs.getBoolean(KEY_MASK_EMAILS, true)

    fun setThemeMode(mode: ThemeMode) {
        prefs.edit().putString(KEY_THEME_MODE, mode.name).apply()
        _state.value = readSnapshot()
    }

    fun setAutoLockMinutes(minutes: Int) {
        prefs.edit().putInt(KEY_AUTO_LOCK_MINUTES, minutes.coerceAtLeast(SessionController.AUTO_LOCK_OFF)).apply()
        _state.value = readSnapshot()
    }

    fun setForegroundServiceEnabled(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_FOREGROUND_SERVICE, enabled).apply()
        _state.value = readSnapshot()
    }

    fun setNotifyTurnDone(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_NOTIFY_TURN_DONE, enabled).apply()
        _state.value = readSnapshot()
    }

    fun setNotifyApproval(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_NOTIFY_APPROVAL, enabled).apply()
        _state.value = readSnapshot()
    }

    fun setNotifyAccountSwap(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_NOTIFY_SWAP, enabled).apply()
        _state.value = readSnapshot()
    }

    fun setNotifyDesktopFinished(enabled: Boolean) {
        prefs.edit().putBoolean(KEY_NOTIFY_DESKTOP, enabled).apply()
        _state.value = readSnapshot()
    }

    fun setMaskEmails(masked: Boolean) {
        prefs.edit().putBoolean(KEY_MASK_EMAILS, masked).apply()
        _state.value = readSnapshot()
    }

    private fun readSnapshot(): UserPreferencesState {
        val rawTheme = prefs.getString(KEY_THEME_MODE, ThemeMode.DARK.name)
        val parsedTheme = runCatching { ThemeMode.valueOf(rawTheme ?: ThemeMode.DARK.name) }
            .getOrDefault(ThemeMode.DARK)
        return UserPreferencesState(
            themeMode = parsedTheme,
            autoLockMinutes = prefs.getInt(KEY_AUTO_LOCK_MINUTES, SessionController.DEFAULT_AUTO_LOCK_MINUTES)
                .coerceAtLeast(SessionController.AUTO_LOCK_OFF),
            foregroundServiceEnabled = prefs.getBoolean(KEY_FOREGROUND_SERVICE, true),
            notifyTurnDone = prefs.getBoolean(KEY_NOTIFY_TURN_DONE, true),
            notifyApproval = prefs.getBoolean(KEY_NOTIFY_APPROVAL, true),
            notifyAccountSwap = prefs.getBoolean(KEY_NOTIFY_SWAP, true),
            notifyDesktopFinished = prefs.getBoolean(KEY_NOTIFY_DESKTOP, true),
            maskEmails = prefs.getBoolean(KEY_MASK_EMAILS, true),
        )
    }

    companion object {
        private const val PREFS_NAME = "agyremote_user_prefs"
        private const val KEY_THEME_MODE = "theme_mode"
        private const val KEY_AUTO_LOCK_MINUTES = "auto_lock_minutes"
        private const val KEY_FOREGROUND_SERVICE = "foreground_service"
        private const val KEY_NOTIFY_TURN_DONE = "notify_turn_done"
        private const val KEY_NOTIFY_APPROVAL = "notify_approval"
        private const val KEY_NOTIFY_SWAP = "notify_account_swap"
        private const val KEY_NOTIFY_DESKTOP = "notify_desktop_finished"
        private const val KEY_MASK_EMAILS = "mask_emails"
    }
}
