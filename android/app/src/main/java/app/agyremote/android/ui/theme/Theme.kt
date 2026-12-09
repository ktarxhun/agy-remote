package app.agyremote.android.ui.theme

import android.app.Activity
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.ColorScheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.ReadOnlyComposable
import androidx.compose.runtime.SideEffect
import androidx.compose.ui.platform.LocalView
import androidx.core.view.WindowCompat

/**
 * Convenience accessor for [LocalAgyColors] matching MaterialTheme's pattern.
 */
object AgyTheme {
    val colors: AgyColors
        @Composable
        @ReadOnlyComposable
        get() = LocalAgyColors.current
}

/**
 * Root Compose theme providing both [LocalAgyColors] semantic tokens and a mapped
 * Material 3 [ColorScheme], plus edge-to-edge system bar icon contrast updates.
 */
@Composable
fun AgyTheme(
    themeMode: ThemeMode = ThemeMode.DARK,
    content: @Composable () -> Unit,
) {
    val useDark = when (themeMode) {
        ThemeMode.DARK -> true
        ThemeMode.LIGHT -> false
        ThemeMode.SYSTEM -> isSystemInDarkTheme()
    }

    val colors = if (useDark) DarkAgyColors else LightAgyColors
    val colorScheme = colors.toMaterialColorScheme()

    val view = LocalView.current
    if (!view.isInEditMode) {
        SideEffect {
            val window = (view.context as? Activity)?.window ?: return@SideEffect
            val controller = WindowCompat.getInsetsController(window, view)
            controller.isAppearanceLightStatusBars = !useDark
            controller.isAppearanceLightNavigationBars = !useDark
        }
    }

    CompositionLocalProvider(LocalAgyColors provides colors) {
        MaterialTheme(
            colorScheme = colorScheme,
            typography = AgyTypography.materialTypography,
            content = content,
        )
    }
}

private fun AgyColors.toMaterialColorScheme(): ColorScheme {
    return if (isDark) {
        darkColorScheme(
            primary = accent,
            onPrimary = onAccent,
            secondary = surfaceSecondary,
            onSecondary = textPrimary,
            background = background,
            onBackground = textPrimary,
            surface = surface,
            onSurface = textPrimary,
            surfaceVariant = surfaceSecondary,
            onSurfaceVariant = textSecondary,
            surfaceContainerLowest = background,
            surfaceContainerLow = surface,
            surfaceContainer = surface,
            surfaceContainerHigh = surfaceSecondary,
            surfaceContainerHighest = border,
            outline = border,
            outlineVariant = border,
            error = error,
            onError = onAccent,
        )
    } else {
        lightColorScheme(
            primary = accent,
            onPrimary = onAccent,
            secondary = surfaceSecondary,
            onSecondary = textPrimary,
            background = background,
            onBackground = textPrimary,
            surface = surface,
            onSurface = textPrimary,
            surfaceVariant = surfaceSecondary,
            onSurfaceVariant = textSecondary,
            surfaceContainerLowest = background,
            surfaceContainerLow = surface,
            surfaceContainer = surface,
            surfaceContainerHigh = surfaceSecondary,
            surfaceContainerHighest = border,
            outline = border,
            outlineVariant = border,
            error = error,
            onError = onAccent,
        )
    }
}
