package app.agyremote.android.ui.diff

import app.agyremote.android.net.FileDiff

enum class DiffLineKind {
    CONTEXT,
    ADDED,
    REMOVED,
    HUNK_HEADER,
    FILE_HEADER,
}

data class DiffLine(
    val kind: DiffLineKind,
    val text: String,
    val oldLineNumber: Int? = null,
    val newLineNumber: Int? = null,
)

data class DiffHunk(
    val header: String,
    val lines: List<DiffLine>,
) {
    fun copyableContent(): String = lines.joinToString("\n") { it.text }
}

data class ParsedDiff(
    val path: String,
    val isBinary: Boolean,
    val isTruncated: Boolean,
    val addedCount: Int,
    val removedCount: Int,
    val hunks: List<DiffHunk>,
    val allLines: List<DiffLine>,
    val bannerMessage: String?,
)

/**
 * Parses unified git diff strings into structured hunks, classified lines,
 * line-number gutters, and binary/truncation fallback banners.
 */
object DiffParser {
    private val hunkHeaderRegex = Regex("""^@@\s+-(\d+)(?:,(\d+))?\s+\+(\d+)(?:,(\d+))?\s+@@.*$""")

    fun parse(diff: FileDiff): ParsedDiff {
        return parseUnified(
            path = diff.path,
            unifiedDiff = diff.unifiedDiff,
            binary = diff.binary,
            truncated = diff.truncated,
        )
    }

    fun parseUnified(
        path: String,
        unifiedDiff: String,
        binary: Boolean = false,
        truncated: Boolean = false,
    ): ParsedDiff {
        val rawLines = if (unifiedDiff.isEmpty()) emptyList() else unifiedDiff.lines()
        val hasBinaryMarker = binary || rawLines.any {
            it.startsWith("Binary files ") || it.startsWith("GIT binary patch")
        }

        val bannerMessage = when {
            hasBinaryMarker -> "İkili (binary) dosya içeriği metin olarak gösterilemiyor."
            truncated -> "Diff boyutu büyük olduğu için kısaltıldı (yalnızca ilk bölüm gösteriliyor)."
            else -> null
        }

        if (hasBinaryMarker) {
            return ParsedDiff(
                path = path,
                isBinary = true,
                isTruncated = truncated,
                addedCount = 0,
                removedCount = 0,
                hunks = emptyList(),
                allLines = emptyList(),
                bannerMessage = bannerMessage,
            )
        }

        val allLines = mutableListOf<DiffLine>()
        val hunks = mutableListOf<DiffHunk>()
        var currentHunkHeader: String? = null
        var currentHunkLines = mutableListOf<DiffLine>()

        var oldLine = 0
        var newLine = 0
        var inHunk = false
        var addedCount = 0
        var removedCount = 0

        fun flushHunk() {
            val header = currentHunkHeader ?: return
            hunks += DiffHunk(header = header, lines = currentHunkLines.toList())
            currentHunkHeader = null
            currentHunkLines = mutableListOf()
        }

        for (raw in rawLines) {
            val hunkMatch = hunkHeaderRegex.matchEntire(raw)
            if (hunkMatch != null) {
                flushHunk()
                inHunk = true
                oldLine = hunkMatch.groupValues[1].toIntOrNull() ?: 1
                newLine = hunkMatch.groupValues[3].toIntOrNull() ?: 1
                val line = DiffLine(
                    kind = DiffLineKind.HUNK_HEADER,
                    text = raw,
                    oldLineNumber = null,
                    newLineNumber = null,
                )
                allLines += line
                currentHunkHeader = raw
                currentHunkLines += line
                continue
            }

            if (raw.startsWith("diff --git ")) {
                flushHunk()
                inHunk = false
            }

            if (!inHunk) {
                val line = DiffLine(
                    kind = DiffLineKind.FILE_HEADER,
                    text = raw,
                    oldLineNumber = null,
                    newLineNumber = null,
                )
                allLines += line
                continue
            }

            if (raw.startsWith("\\ No newline at end of file")) {
                val line = DiffLine(
                    kind = DiffLineKind.FILE_HEADER,
                    text = raw,
                    oldLineNumber = null,
                    newLineNumber = null,
                )
                allLines += line
                currentHunkLines += line
                continue
            }

            when {
                raw.startsWith("+") -> {
                    addedCount++
                    val line = DiffLine(
                        kind = DiffLineKind.ADDED,
                        text = raw,
                        oldLineNumber = null,
                        newLineNumber = newLine,
                    )
                    newLine++
                    allLines += line
                    currentHunkLines += line
                }
                raw.startsWith("-") -> {
                    removedCount++
                    val line = DiffLine(
                        kind = DiffLineKind.REMOVED,
                        text = raw,
                        oldLineNumber = oldLine,
                        newLineNumber = null,
                    )
                    oldLine++
                    allLines += line
                    currentHunkLines += line
                }
                else -> {
                    val line = DiffLine(
                        kind = DiffLineKind.CONTEXT,
                        text = raw,
                        oldLineNumber = oldLine,
                        newLineNumber = newLine,
                    )
                    oldLine++
                    newLine++
                    allLines += line
                    currentHunkLines += line
                }
            }
        }
        flushHunk()

        return ParsedDiff(
            path = path,
            isBinary = false,
            isTruncated = truncated,
            addedCount = addedCount,
            removedCount = removedCount,
            hunks = hunks,
            allLines = allLines,
            bannerMessage = bannerMessage,
        )
    }
}
