package app.agyremote.android.ui.skia

import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import app.agyremote.android.ui.theme.LocalAgyColors
import kotlin.math.roundToInt

/**
 * Segment distribution for a 5-block diff heat bar.
 */
internal data class DiffSegmentCounts(
    val addedSegments: Int,
    val removedSegments: Int,
    val neutralSegments: Int,
)

internal fun computeDiffSegments(
    added: Int,
    removed: Int,
    totalSegments: Int = 5,
): DiffSegmentCounts {
    if (totalSegments <= 0) {
        return DiffSegmentCounts(0, 0, 0)
    }

    val safeAdded = added.coerceAtLeast(0)
    val safeRemoved = removed.coerceAtLeast(0)
    val total = safeAdded.toLong() + safeRemoved.toLong()

    if (total == 0L) {
        return DiffSegmentCounts(
            addedSegments = 0,
            removedSegments = 0,
            neutralSegments = totalSegments,
        )
    }
    if (safeAdded > 0 && safeRemoved == 0) {
        return DiffSegmentCounts(
            addedSegments = totalSegments,
            removedSegments = 0,
            neutralSegments = 0,
        )
    }
    if (safeRemoved > 0 && safeAdded == 0) {
        return DiffSegmentCounts(
            addedSegments = 0,
            removedSegments = totalSegments,
            neutralSegments = 0,
        )
    }

    if (safeAdded == safeRemoved) {
        val half = totalSegments / 2
        return DiffSegmentCounts(
            addedSegments = half,
            removedSegments = half,
            neutralSegments = totalSegments - (half * 2),
        )
    }

    val maxMinority = ((totalSegments - 1) / 2).coerceAtLeast(1)
    return if (safeAdded < safeRemoved) {
        val rawAdded = (safeAdded.toDouble() / total.toDouble()) * totalSegments
        val addedSeg = rawAdded.roundToInt().coerceIn(1, maxMinority)
        DiffSegmentCounts(
            addedSegments = addedSeg,
            removedSegments = totalSegments - addedSeg,
            neutralSegments = 0,
        )
    } else {
        val rawRemoved = (safeRemoved.toDouble() / total.toDouble()) * totalSegments
        val removedSeg = rawRemoved.roundToInt().coerceIn(1, maxMinority)
        DiffSegmentCounts(
            addedSegments = totalSegments - removedSeg,
            removedSegments = removedSeg,
            neutralSegments = 0,
        )
    }
}

/**
 * Crisp 5-segment Skia diff gutter heat bar displaying added vs removed line ratios.
 */
@Composable
fun DiffGutterCanvas(
    added: Int,
    removed: Int,
    modifier: Modifier = Modifier,
) {
    val colors = LocalAgyColors.current
    val segments = computeDiffSegments(added = added, removed = removed)
    val totalBlocks = segments.addedSegments + segments.removedSegments + segments.neutralSegments

    Spacer(
        modifier = modifier
            .defaultMinSize(minWidth = 38.dp, minHeight = 8.dp)
            .semantics {
                contentDescription = "Degisiklik ozeti arti $added eksi $removed"
            }
            .drawBehind {
                if (totalBlocks <= 0) return@drawBehind

                val gapPx = 2.dp.toPx()
                val totalGap = gapPx * (totalBlocks - 1)
                val blockWidth = ((size.width - totalGap) / totalBlocks).coerceAtLeast(1f)
                val blockHeight = size.height
                val corner = CornerRadius(2.dp.toPx(), 2.dp.toPx())
                val neutralColor = colors.border

                for (index in 0 until totalBlocks) {
                    val color = when {
                        index < segments.addedSegments -> colors.diffAddFg
                        index < segments.addedSegments + segments.removedSegments -> colors.diffDelFg
                        else -> neutralColor
                    }
                    val left = index * (blockWidth + gapPx)
                    drawRoundRect(
                        color = color,
                        topLeft = Offset(left, 0f),
                        size = Size(width = blockWidth, height = blockHeight),
                        cornerRadius = corner,
                    )
                }
            },
    )
}
