package app.agyremote.android.ui.skia

import android.graphics.RuntimeShader
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.ShaderBrush
import androidx.compose.ui.graphics.drawscope.ContentDrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.node.CompositionLocalConsumerModifierNode
import androidx.compose.ui.node.DrawModifierNode
import androidx.compose.ui.node.ModifierNodeElement
import androidx.compose.ui.node.currentValueOf
import androidx.compose.ui.node.invalidateDraw
import androidx.compose.ui.platform.InspectorInfo
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import app.agyremote.android.ui.theme.LocalAgyColors
import kotlinx.coroutines.Job
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

internal const val THINKING_SHIMMER_TIME_WRAP_SECONDS = 628.31853f

internal const val THINKING_SHIMMER_AGSL = """
uniform float2 u_resolution;
uniform float u_time;
uniform float3 u_accentColor;
uniform float3 u_slateColor;

half4 main(float2 fragCoord) {
    float2 res = max(u_resolution, float2(1.0));
    float2 center = res * 0.5;
    float2 p = fragCoord - center;

    // Angle around container perimeter, rotating smoothly at 2.0 rad/s
    float angle = atan(p.y, p.x);
    float sweep = angle - (u_time * 2.0);

    // Primary terracotta beam + subtle opposite secondary gleam
    float primaryBeam = pow(max(0.0, 0.5 + 0.5 * cos(sweep)), 5.0);
    float secondaryBeam = pow(max(0.0, 0.5 + 0.5 * cos(sweep + 3.14159)), 6.0) * 0.30;
    float glow = clamp(primaryBeam + secondaryBeam, 0.0, 1.0);

    // Subtle warm highlight at peak of the sweeping arc
    float3 warmHighlight = mix(u_accentColor, float3(0.98, 0.85, 0.75), 0.35);
    float3 baseStroke = mix(u_slateColor, u_accentColor, 0.18);
    float3 col = mix(baseStroke, warmHighlight, glow);

    float alpha = mix(0.45, 1.0, glow);
    return half4(col * alpha, alpha);
}
"""

/**
 * Draws an animated AGSL terracotta-to-warm-slate perimeter border when [active] is true,
 * and falls back to a clean static 1.dp hairline border when idle. Implemented directly as a
 * [Modifier.Node] to avoid subcomposition overhead and eliminate per-frame recompositions.
 */
fun Modifier.thinkingShimmerBorder(
    active: Boolean,
    cornerRadius: Dp = 14.dp,
    strokeWidth: Dp = 1.5.dp,
): Modifier = this then ThinkingShimmerBorderElement(
    active = active,
    cornerRadius = cornerRadius,
    strokeWidth = strokeWidth,
)

private data class ThinkingShimmerBorderElement(
    val active: Boolean,
    val cornerRadius: Dp,
    val strokeWidth: Dp,
) : ModifierNodeElement<ThinkingShimmerBorderNode>() {

    override fun create(): ThinkingShimmerBorderNode {
        return ThinkingShimmerBorderNode(
            active = active,
            cornerRadius = cornerRadius,
            strokeWidth = strokeWidth,
        )
    }

    override fun update(node: ThinkingShimmerBorderNode) {
        node.updateParams(
            active = active,
            cornerRadius = cornerRadius,
            strokeWidth = strokeWidth,
        )
    }

    override fun InspectorInfo.inspectableProperties() {
        name = "thinkingShimmerBorder"
        properties["active"] = active
        properties["cornerRadius"] = cornerRadius
        properties["strokeWidth"] = strokeWidth
    }
}

private class ThinkingShimmerBorderNode(
    private var active: Boolean,
    private var cornerRadius: Dp,
    private var strokeWidth: Dp,
) : DrawModifierNode, CompositionLocalConsumerModifierNode, Modifier.Node() {

    private var animationJob: Job? = null
    private var timeSeconds: Float = 0f

    private var cachedShader: RuntimeShader? = null
    private var cachedBrush: ShaderBrush? = null

    override fun onAttach() {
        if (active) {
            startAnimation()
        }
    }

    override fun onDetach() {
        stopAnimation()
    }

    fun updateParams(active: Boolean, cornerRadius: Dp, strokeWidth: Dp) {
        val activeChanged = this.active != active
        this.active = active
        this.cornerRadius = cornerRadius
        this.strokeWidth = strokeWidth

        if (isAttached && activeChanged) {
            if (active) {
                startAnimation()
            } else {
                stopAnimation()
            }
        }
        invalidateDraw()
    }

    private fun startAnimation() {
        if (animationJob?.isActive == true) return
        animationJob = coroutineScope.launch {
            var startNanos = 0L
            while (isActive) {
                withFrameNanos { frameNanos ->
                    if (startNanos == 0L) {
                        startNanos = frameNanos
                    }
                    timeSeconds = ((frameNanos - startNanos) * 1e-9f) % THINKING_SHIMMER_TIME_WRAP_SECONDS
                }
                invalidateDraw()
            }
        }
    }

    private fun stopAnimation() {
        animationJob?.cancel()
        animationJob = null
        timeSeconds = 0f
    }

    private fun ensureBrush(): Pair<RuntimeShader, ShaderBrush> {
        val existingShader = cachedShader
        val existingBrush = cachedBrush
        if (existingShader != null && existingBrush != null) {
            return existingShader to existingBrush
        }
        val shader = RuntimeShader(THINKING_SHIMMER_AGSL)
        val brush = ShaderBrush(shader)
        cachedShader = shader
        cachedBrush = brush
        return shader to brush
    }

    override fun ContentDrawScope.draw() {
        drawContent()

        val colors = currentValueOf(LocalAgyColors)
        val radiusPx = cornerRadius.toPx()

        if (!active) {
            val idleStrokePx = 1.dp.toPx()
            val halfStroke = idleStrokePx * 0.5f
            val insetRadius = (radiusPx - halfStroke).coerceAtLeast(0f)
            drawRoundRect(
                color = colors.border,
                topLeft = Offset(halfStroke, halfStroke),
                size = Size(
                    width = (size.width - idleStrokePx).coerceAtLeast(0f),
                    height = (size.height - idleStrokePx).coerceAtLeast(0f),
                ),
                cornerRadius = CornerRadius(insetRadius, insetRadius),
                style = Stroke(width = idleStrokePx),
            )
            return
        }

        val activeStrokePx = strokeWidth.toPx()
        val halfStroke = activeStrokePx * 0.5f
        val insetRadius = (radiusPx - halfStroke).coerceAtLeast(0f)

        val (shader, brush) = ensureBrush()
        shader.setFloatUniform("u_resolution", size.width, size.height)
        shader.setFloatUniform("u_time", timeSeconds)
        shader.setFloatUniform(
            "u_accentColor",
            colors.accent.red,
            colors.accent.green,
            colors.accent.blue,
        )
        shader.setFloatUniform(
            "u_slateColor",
            colors.textMuted.red,
            colors.textMuted.green,
            colors.textMuted.blue,
        )

        drawRoundRect(
            brush = brush,
            topLeft = Offset(halfStroke, halfStroke),
            size = Size(
                width = (size.width - activeStrokePx).coerceAtLeast(0f),
                height = (size.height - activeStrokePx).coerceAtLeast(0f),
            ),
            cornerRadius = CornerRadius(insetRadius, insetRadius),
            style = Stroke(width = activeStrokePx),
        )
    }
}
