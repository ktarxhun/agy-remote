package app.agyremote.android.ui.skia

import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import app.agyremote.android.ui.theme.AgyColors
import app.agyremote.android.ui.theme.LocalAgyColors
import kotlin.math.roundToInt

/**
 * Semantic quota state derived from remaining fraction and account tier.
 */
enum class QuotaHealth {
    HEALTHY,
    WARNING,
    CRITICAL,
    FREE_TIER,
}

internal fun clampQuotaFraction(fraction: Float): Float {
    if (fraction.isNaN()) return 0f
    return fraction.coerceIn(0f, 1f)
}

internal fun resolveQuotaHealth(fraction: Float, isPro: Boolean): QuotaHealth {
    if (!isPro) return QuotaHealth.FREE_TIER
    val clamped = clampQuotaFraction(fraction)
    return when {
        clamped > 0.50f -> QuotaHealth.HEALTHY
        clamped >= 0.20f -> QuotaHealth.WARNING
        else -> QuotaHealth.CRITICAL
    }
}

private fun resolveQuotaColor(health: QuotaHealth, colors: AgyColors): Color {
    return when (health) {
        QuotaHealth.HEALTHY -> colors.success
        QuotaHealth.WARNING -> colors.approvalAmber
        QuotaHealth.CRITICAL -> colors.error
        QuotaHealth.FREE_TIER -> colors.textMuted
    }
}

/**
 * Custom Skia horizontal rounded quota gauge with subtle quarter ticks and
 * semantic health tinting (green >50%, amber 20-50%, red <20%, muted grey for Free tier).
 */
@Composable
fun QuotaCanvasGauge(
    fraction: Float,
    isPro: Boolean,
    modifier: Modifier = Modifier,
) {
    val colors = LocalAgyColors.current
    val clamped = clampQuotaFraction(fraction)
    val health = resolveQuotaHealth(clamped, isPro)
    val fillColor = resolveQuotaColor(health, colors)

    val animatedFraction = animateFloatAsState(
        targetValue = clamped,
        animationSpec = tween(durationMillis = 320, easing = FastOutSlowInEasing),
        label = "quotaBarFraction",
    )

    val percentText = (clamped * 100f).roundToInt()

    Spacer(
        modifier = modifier
            .defaultMinSize(minWidth = 88.dp, minHeight = 8.dp)
            .semantics {
                contentDescription = "Kota doluluk orani yuzde $percentText"
            }
            .drawBehind {
                val trackHeight = size.height
                val radius = CornerRadius(trackHeight * 0.5f, trackHeight * 0.5f)
                val borderStroke = 0.75.dp.toPx()

                // Capsule track background
                drawRoundRect(
                    color = colors.surfaceSecondary,
                    size = size,
                    cornerRadius = radius,
                )

                // Proportional filled bar
                val currentFraction = animatedFraction.value.coerceIn(0f, 1f)
                if (currentFraction > 0f) {
                    val fillWidth = (size.width * currentFraction)
                        .coerceAtLeast(trackHeight.coerceAtMost(size.width))
                    drawRoundRect(
                        color = fillColor,
                        size = Size(width = fillWidth, height = trackHeight),
                        cornerRadius = radius,
                    )
                }

                // Subtle segmented ticks at 25%, 50%, 75%
                val tickWidth = 1.dp.toPx()
                val tickColor = colors.background.copy(alpha = 0.45f)
                val fractions = floatArrayOf(0.25f, 0.50f, 0.75f)
                for (i in fractions.indices) {
                    val x = size.width * fractions[i]
                    drawLine(
                        color = tickColor,
                        start = Offset(x, trackHeight * 0.18f),
                        end = Offset(x, trackHeight * 0.82f),
                        strokeWidth = tickWidth,
                    )
                }

                // Crisp outer hairline
                drawRoundRect(
                    color = colors.border,
                    topLeft = Offset(borderStroke * 0.5f, borderStroke * 0.5f),
                    size = Size(
                        width = (size.width - borderStroke).coerceAtLeast(0f),
                        height = (size.height - borderStroke).coerceAtLeast(0f),
                    ),
                    cornerRadius = radius,
                    style = Stroke(width = borderStroke),
                )
            },
    )
}

/**
 * Circular Skia quota ring gauge for compact account pills and summary cards.
 */
@Composable
fun QuotaRingGauge(
    fraction: Float,
    isPro: Boolean,
    modifier: Modifier = Modifier,
    strokeWidth: Dp = 3.5.dp,
) {
    val colors = LocalAgyColors.current
    val clamped = clampQuotaFraction(fraction)
    val health = resolveQuotaHealth(clamped, isPro)
    val fillColor = resolveQuotaColor(health, colors)

    val animatedFraction = animateFloatAsState(
        targetValue = clamped,
        animationSpec = tween(durationMillis = 320, easing = FastOutSlowInEasing),
        label = "quotaRingFraction",
    )

    Spacer(
        modifier = modifier
            .defaultMinSize(minWidth = 28.dp, minHeight = 28.dp)
            .drawBehind {
                val strokePx = strokeWidth.toPx()
                val diameter = minOf(size.width, size.height) - strokePx
                if (diameter <= 0f) return@drawBehind

                val topLeft = Offset(
                    x = (size.width - diameter) * 0.5f,
                    y = (size.height - diameter) * 0.5f,
                )
                val arcSize = Size(diameter, diameter)

                drawArc(
                    color = colors.surfaceSecondary,
                    startAngle = 0f,
                    sweepAngle = 360f,
                    useCenter = false,
                    topLeft = topLeft,
                    size = arcSize,
                    style = Stroke(width = strokePx, cap = StrokeCap.Round),
                )

                val sweep = 360f * animatedFraction.value.coerceIn(0f, 1f)
                if (sweep > 0f) {
                    drawArc(
                        color = fillColor,
                        startAngle = -90f,
                        sweepAngle = sweep,
                        useCenter = false,
                        topLeft = topLeft,
                        size = arcSize,
                        style = Stroke(width = strokePx, cap = StrokeCap.Round),
                    )
                }
            },
    )
}
