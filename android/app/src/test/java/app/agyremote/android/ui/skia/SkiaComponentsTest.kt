package app.agyremote.android.ui.skia

import androidx.compose.ui.graphics.Color
import app.agyremote.android.ui.theme.DarkAgyColors
import app.agyremote.android.ui.theme.LightAgyColors
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SkiaComponentsTest {

    @Test
    fun clampQuotaFractionBoundsAndNaN() {
        assertEquals(0f, clampQuotaFraction(-0.5f), 1e-6f)
        assertEquals(0f, clampQuotaFraction(0f), 1e-6f)
        assertEquals(0.42f, clampQuotaFraction(0.42f), 1e-6f)
        assertEquals(1f, clampQuotaFraction(1f), 1e-6f)
        assertEquals(1f, clampQuotaFraction(1.8f), 1e-6f)
        assertEquals(0f, clampQuotaFraction(Float.NaN), 1e-6f)
    }

    @Test
    fun resolveQuotaHealthAppliesThresholdsAndFreeTierOverride() {
        assertEquals(QuotaHealth.HEALTHY, resolveQuotaHealth(0.85f, isPro = true))
        assertEquals(QuotaHealth.HEALTHY, resolveQuotaHealth(0.51f, isPro = true))
        assertEquals(QuotaHealth.WARNING, resolveQuotaHealth(0.50f, isPro = true))
        assertEquals(QuotaHealth.WARNING, resolveQuotaHealth(0.20f, isPro = true))
        assertEquals(QuotaHealth.CRITICAL, resolveQuotaHealth(0.19f, isPro = true))
        assertEquals(QuotaHealth.CRITICAL, resolveQuotaHealth(0.0f, isPro = true))

        assertEquals(QuotaHealth.FREE_TIER, resolveQuotaHealth(0.95f, isPro = false))
        assertEquals(QuotaHealth.FREE_TIER, resolveQuotaHealth(0.35f, isPro = false))
        assertEquals(QuotaHealth.FREE_TIER, resolveQuotaHealth(0.05f, isPro = false))
    }

    @Test
    fun diffGutterSegmentsHandleEdgeAndProportionalCases() {
        assertEquals(DiffSegmentCounts(0, 0, 5), computeDiffSegments(0, 0))
        assertEquals(DiffSegmentCounts(5, 0, 0), computeDiffSegments(10, 0))
        assertEquals(DiffSegmentCounts(0, 5, 0), computeDiffSegments(0, 10))
        assertEquals(DiffSegmentCounts(2, 2, 1), computeDiffSegments(50, 50))
        assertEquals(DiffSegmentCounts(1, 4, 0), computeDiffSegments(1, 100))
        assertEquals(DiffSegmentCounts(4, 1, 0), computeDiffSegments(100, 1))
        assertEquals(DiffSegmentCounts(0, 0, 5), computeDiffSegments(-4, -9))

        val samples = listOf(0, 1, 2, 5, 13, 50, 200, 10_000)
        for (a in samples) {
            for (r in samples) {
                val seg = computeDiffSegments(a, r)
                assertEquals(5, seg.addedSegments + seg.removedSegments + seg.neutralSegments)
                assertTrue(seg.addedSegments >= 0 && seg.removedSegments >= 0 && seg.neutralSegments >= 0)
            }
        }
    }

    @Test
    fun agslShaderSourcesFollowAndroidRuntimeShaderInvariants() {
        val shaders = listOf(LOCK_MESH_AGSL, THINKING_SHIMMER_AGSL)
        for (src in shaders) {
            assertTrue("Missing AGSL main entry point", src.contains("half4 main(float2"))
            assertTrue("Missing u_resolution uniform", src.contains("uniform float2 u_resolution;"))
            assertTrue("Missing u_time uniform", src.contains("uniform float u_time;"))
            assertFalse("Invalid GLSL atan2 function in AGSL", src.contains("atan2("))
            assertFalse("Invalid GLSL vec2 type in AGSL", src.contains("vec2("))
            assertFalse("Invalid GLSL vec4 type in AGSL", src.contains("vec4("))
            assertFalse("Invalid GLSL gl_FragColor in AGSL", src.contains("gl_FragColor"))
        }

        assertTrue(LOCK_MESH_AGSL.contains("uniform float3 u_baseColor;"))
        assertTrue(LOCK_MESH_AGSL.contains("uniform float3 u_elevatedColor;"))
        assertTrue(LOCK_MESH_AGSL.contains("uniform float3 u_accentColor;"))
        assertTrue(LOCK_MESH_TIME_WRAP_SECONDS > 0f && LOCK_MESH_TIME_WRAP_SECONDS.isFinite())

        assertTrue(THINKING_SHIMMER_AGSL.contains("uniform float3 u_accentColor;"))
        assertTrue(THINKING_SHIMMER_AGSL.contains("uniform float3 u_slateColor;"))
    }

    @Test
    fun claudeCodePaletteTokensMatchExactSpec() {
        assertEquals(Color(0xFF141413), DarkAgyColors.background)
        assertEquals(Color(0xFF1D1C1A), DarkAgyColors.surface)
        assertEquals(Color(0xFF262522), DarkAgyColors.surfaceSecondary)
        assertEquals(Color(0xFF33312D), DarkAgyColors.border)
        assertEquals(Color(0xFFD97757), DarkAgyColors.accent)
        assertEquals(Color(0xFFC46343), DarkAgyColors.accentPressed)
        assertEquals(Color(0xFFF4F2EC), DarkAgyColors.textPrimary)
        assertEquals(Color(0xFFA39E93), DarkAgyColors.textSecondary)
        assertEquals(Color(0xFF706C64), DarkAgyColors.textMuted)
        assertEquals(Color(0xFF173222), DarkAgyColors.diffAddBg)
        assertEquals(Color(0xFF4ADE80), DarkAgyColors.diffAddFg)
        assertEquals(Color(0xFF3A1C1F), DarkAgyColors.diffDelBg)
        assertEquals(Color(0xFFF87171), DarkAgyColors.diffDelFg)
        assertEquals(Color(0xFFE5A93C), DarkAgyColors.approvalAmber)

        assertEquals(Color(0xFFFAF9F5), LightAgyColors.background)
        assertEquals(Color(0xFFF0EEE6), LightAgyColors.surface)
        assertEquals(Color(0xFFE7E4DA), LightAgyColors.surfaceSecondary)
        assertEquals(Color(0xFFE5E2D9), LightAgyColors.border)
        assertEquals(Color(0xFFC86443), LightAgyColors.accent)
        assertEquals(Color(0xFFB25435), LightAgyColors.accentPressed)
        assertEquals(Color(0xFF1C1B19), LightAgyColors.textPrimary)
        assertEquals(Color(0xFF5E5A52), LightAgyColors.textSecondary)
        assertEquals(Color(0xFF8A857B), LightAgyColors.textMuted)
        assertEquals(Color(0xFFDCFCE7), LightAgyColors.diffAddBg)
        assertEquals(Color(0xFF15803D), LightAgyColors.diffAddFg)
        assertEquals(Color(0xFFFEE2E2), LightAgyColors.diffDelBg)
        assertEquals(Color(0xFFB91C1C), LightAgyColors.diffDelFg)
        assertEquals(Color(0xFFB45309), LightAgyColors.approvalAmber)
    }
}
