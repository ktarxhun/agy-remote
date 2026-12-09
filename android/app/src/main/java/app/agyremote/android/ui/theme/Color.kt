package app.agyremote.android.ui.theme

import androidx.compose.runtime.Immutable
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.graphics.Color

/**
 * Theme appearance mode selectable by the user.
 */
enum class ThemeMode {
    DARK,
    LIGHT,
    SYSTEM,
}

/**
 * Semantic color palette modeled after Claude Code mobile's warm charcoal dark
 * and warm cream light surfaces.
 */
@Immutable
data class AgyColors(
    val isDark: Boolean,
    val background: Color,
    val surface: Color,
    val surfaceSecondary: Color,
    val border: Color,
    val accent: Color,
    val accentPressed: Color,
    val onAccent: Color,
    val textPrimary: Color,
    val textSecondary: Color,
    val textMuted: Color,
    val diffAddBg: Color,
    val diffAddFg: Color,
    val diffDelBg: Color,
    val diffDelFg: Color,
    val approvalAmber: Color,
    val running: Color,
    val success: Color,
    val error: Color,
)

val DarkAgyColors = AgyColors(
    isDark = true,
    background = Color(0xFF141413),
    surface = Color(0xFF1D1C1A),
    surfaceSecondary = Color(0xFF262522),
    border = Color(0xFF33312D),
    accent = Color(0xFFD97757),
    accentPressed = Color(0xFFC46343),
    onAccent = Color(0xFFFAF9F5),
    textPrimary = Color(0xFFF4F2EC),
    textSecondary = Color(0xFFA39E93),
    textMuted = Color(0xFF706C64),
    diffAddBg = Color(0xFF173222),
    diffAddFg = Color(0xFF4ADE80),
    diffDelBg = Color(0xFF3A1C1F),
    diffDelFg = Color(0xFFF87171),
    approvalAmber = Color(0xFFE5A93C),
    running = Color(0xFFD97757),
    success = Color(0xFF4ADE80),
    error = Color(0xFFF87171),
)

val LightAgyColors = AgyColors(
    isDark = false,
    background = Color(0xFFFAF9F5),
    surface = Color(0xFFF0EEE6),
    surfaceSecondary = Color(0xFFE7E4DA),
    border = Color(0xFFE5E2D9),
    accent = Color(0xFFC86443),
    accentPressed = Color(0xFFB25435),
    onAccent = Color(0xFFFAF9F5),
    textPrimary = Color(0xFF1C1B19),
    textSecondary = Color(0xFF5E5A52),
    textMuted = Color(0xFF8A857B),
    diffAddBg = Color(0xFFDCFCE7),
    diffAddFg = Color(0xFF15803D),
    diffDelBg = Color(0xFFFEE2E2),
    diffDelFg = Color(0xFFB91C1C),
    approvalAmber = Color(0xFFB45309),
    running = Color(0xFFC86443),
    success = Color(0xFF15803D),
    error = Color(0xFFB91C1C),
)

val LocalAgyColors = staticCompositionLocalOf { DarkAgyColors }
