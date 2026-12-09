package app.agyremote.android.ui.skia

import android.graphics.RuntimeShader
import androidx.compose.foundation.layout.Spacer
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.graphics.ShaderBrush
import app.agyremote.android.ui.theme.AgyColors
import app.agyremote.android.ui.theme.LocalAgyColors

/**
 * Exact 100 * 2 * PI wrap period in seconds. Because every angular frequency in
 * [LOCK_MESH_AGSL] is a multiple of 0.1 rad/s, wrapping at 100 * 2 * PI produces
 * zero phase discontinuity while keeping float precision stable indefinitely.
 */
internal const val LOCK_MESH_TIME_WRAP_SECONDS = 628.31853f

internal const val LOCK_MESH_AGSL = """
uniform float2 u_resolution;
uniform float u_time;
uniform float3 u_baseColor;
uniform float3 u_elevatedColor;
uniform float3 u_accentColor;
uniform float u_accentStrength;

half4 main(float2 fragCoord) {
    float2 res = max(u_resolution, float2(1.0));
    float2 uv = fragCoord / res;
    float aspect = res.x / res.y;
    float2 p = (uv - 0.5) * float2(aspect, 1.0);

    // Organic domain warp driven by rational angular frequencies
    float t1 = u_time * 0.2;
    float t2 = u_time * 0.3;
    float t3 = u_time * 0.1;

    float2 c1 = float2(0.32 * sin(t1) + 0.10 * cos(t2), 0.26 * cos(t1 * 1.5));
    float2 c2 = float2(-0.28 * cos(t2) + 0.12 * sin(t3), -0.24 * sin(t1) + 0.10);
    float2 c3 = float2(0.18 * sin(t3 * 2.0), 0.30 * sin(t2 * 0.5) - 0.15);

    float warp = 0.08 * sin(p.x * 2.4 + t2) * cos(p.y * 2.2 - t1);

    float d1 = length(p - c1) + warp;
    float d2 = length(p - c2) - warp * 0.7;
    float d3 = length(p - c3);

    float blob1 = exp(-d1 * d1 * 2.6);
    float blob2 = exp(-d2 * d2 * 2.2);
    float blob3 = exp(-d3 * d3 * 1.8);

    float3 col = u_baseColor;
    col = mix(col, u_elevatedColor, clamp(blob2 * 0.75 + blob3 * 0.45, 0.0, 1.0));
    col = mix(col, u_accentColor, clamp(blob1 * u_accentStrength + blob3 * (u_accentStrength * 0.35), 0.0, 0.28));

    // Subtle radial vignette for depth
    float vig = smoothstep(1.15, 0.2, length(p));
    col = mix(u_baseColor * 0.94, col, 0.65 + 0.35 * vig);

    // Micro-dither to prevent 8-bit OLED banding
    float dither = fract(sin(dot(fragCoord, float2(12.9898, 78.233))) * 43758.5453) - 0.5;
    col += dither * (1.0 / 255.0);

    return half4(clamp(col, 0.0, 1.0), 1.0);
}
"""

/**
 * Full-bleed AGSL [RuntimeShader] ambient mesh backdrop for lock and pairing screens.
 * Reads animation time strictly inside `onDrawBehind` so frame ticks never trigger
 * Compose recomposition or layout passes.
 */
@Composable
fun LockMeshBackground(
    modifier: Modifier = Modifier,
    colors: AgyColors = LocalAgyColors.current,
) {
    val shader = remember { RuntimeShader(LOCK_MESH_AGSL) }
    val brush = remember(shader) { ShaderBrush(shader) }
    val timeState = remember { mutableFloatStateOf(0f) }

    LaunchedEffect(Unit) {
        var startNanos = 0L
        while (true) {
            withFrameNanos { frameNanos ->
                if (startNanos == 0L) {
                    startNanos = frameNanos
                }
                val elapsedSeconds = (frameNanos - startNanos) * 1e-9f
                timeState.floatValue = elapsedSeconds % LOCK_MESH_TIME_WRAP_SECONDS
            }
        }
    }

    Spacer(
        modifier = modifier.drawWithCache {
            shader.setFloatUniform("u_resolution", size.width, size.height)
            shader.setFloatUniform(
                "u_baseColor",
                colors.background.red,
                colors.background.green,
                colors.background.blue,
            )
            shader.setFloatUniform(
                "u_elevatedColor",
                colors.surfaceSecondary.red,
                colors.surfaceSecondary.green,
                colors.surfaceSecondary.blue,
            )
            shader.setFloatUniform(
                "u_accentColor",
                colors.accent.red,
                colors.accent.green,
                colors.accent.blue,
            )
            shader.setFloatUniform(
                "u_accentStrength",
                if (colors.isDark) 0.20f else 0.13f,
            )

            onDrawBehind {
                shader.setFloatUniform("u_time", timeState.floatValue)
                drawRect(brush)
            }
        },
    )
}
