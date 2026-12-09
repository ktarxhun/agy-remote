package app.agyremote.android.ui.quota

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AutoMode
import androidx.compose.material.icons.rounded.CheckCircle
import androidx.compose.material.icons.rounded.ExpandLess
import androidx.compose.material.icons.rounded.ExpandMore
import androidx.compose.material.icons.rounded.Refresh
import androidx.compose.material.icons.rounded.SkipNext
import androidx.compose.material.icons.rounded.Visibility
import androidx.compose.material.icons.rounded.VisibilityOff
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import app.agyremote.android.net.AutoSwapStatus
import app.agyremote.android.ui.skia.QuotaCanvasGauge
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography
import kotlin.math.roundToInt

/**
 * agy-swap Quota & Account Rotation Bottom Sheet.
 * Pins the 4 Pro accounts prominently at top, places the 4 Free backup accounts in a
 * collapsible section below, exposes masked/full email toggle, auto-swap circuit status,
 * Refresh (swap.refresh), Next Account (swap.next), and 1-tap switch (swap.switch).
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun QuotaBottomSheet(
    viewModel: QuotaViewModel,
    onDismiss: () -> Unit,
) {
    val uiState by viewModel.uiState.collectAsStateWithLifecycle()
    val colors = AgyTheme.colors
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)

    LaunchedEffect(Unit) {
        viewModel.loadSnapshot()
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        containerColor = colors.surface,
        contentColor = colors.textPrimary,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding(),
        ) {
            // Header + actions
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 18.dp, vertical = 6.dp),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Text(
                        text = "agy-swap Hesap ve Kota",
                        style = AgyTypography.title,
                        color = colors.textPrimary,
                    )
                    Text(
                        text = "${uiState.proAccounts.size} Pro · ${uiState.freeAccounts.size} Free hesap",
                        style = AgyTypography.caption,
                        color = colors.textMuted,
                    )
                }

                Row(verticalAlignment = Alignment.CenterVertically) {
                    IconButton(onClick = viewModel::toggleMaskEmails) {
                        Icon(
                            imageVector = if (uiState.maskEmails) {
                                Icons.Rounded.VisibilityOff
                            } else {
                                Icons.Rounded.Visibility
                            },
                            contentDescription = if (uiState.maskEmails) {
                                "E-postaları Göster"
                            } else {
                                "E-postaları Gizle"
                            },
                            tint = if (uiState.maskEmails) colors.textSecondary else colors.accent,
                        )
                    }
                    IconButton(
                        onClick = viewModel::refresh,
                        enabled = !uiState.isLoading && !uiState.isMutating,
                    ) {
                        if (uiState.isLoading) {
                            CircularProgressIndicator(
                                modifier = Modifier.size(18.dp),
                                strokeWidth = 2.dp,
                                color = colors.accent,
                            )
                        } else {
                            Icon(
                                imageVector = Icons.Rounded.Refresh,
                                contentDescription = "Kotaları Yenile",
                                tint = colors.textPrimary,
                            )
                        }
                    }
                }
            }

            uiState.errorMessage?.let { err ->
                Surface(
                    shape = RoundedCornerShape(10.dp),
                    color = colors.diffDelBg,
                    border = BorderStroke(1.dp, colors.error.copy(alpha = 0.45f)),
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 18.dp, vertical = 6.dp),
                ) {
                    Text(
                        text = err,
                        style = AgyTypography.bodyMedium,
                        color = colors.diffDelFg,
                        modifier = Modifier.padding(horizontal = 12.dp, vertical = 8.dp),
                    )
                }
            }

            LazyColumn(
                modifier = Modifier
                    .fillMaxWidth()
                    .weight(1f, fill = false),
                contentPadding = PaddingValues(horizontal = 18.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                item(key = "auto_swap_banner") {
                    AutoSwapStatusCard(autoSwap = uiState.autoSwap)
                }

                item(key = "pro_header") {
                    Text(
                        text = "Pro Hesaplar (Birincil)",
                        style = AgyTypography.label,
                        color = colors.textSecondary,
                        modifier = Modifier.padding(top = 4.dp),
                    )
                }

                if (uiState.proAccounts.isEmpty()) {
                    item(key = "pro_empty") {
                        Text(
                            text = if (uiState.isLoading) "Hesaplar yükleniyor..." else "Pro hesap bulunamadı.",
                            style = AgyTypography.bodyMedium,
                            color = colors.textMuted,
                            modifier = Modifier.padding(vertical = 8.dp),
                        )
                    }
                } else {
                    items(uiState.proAccounts, key = { "pro_${it.email}" }) { account ->
                        AccountQuotaCard(
                            account = account,
                            enabled = !uiState.isMutating,
                            onSelect = { viewModel.switchToAccount(account.email) },
                        )
                    }
                }

                if (uiState.freeAccounts.isNotEmpty()) {
                    item(key = "free_header") {
                        HorizontalDivider(color = colors.border, thickness = 1.dp)
                        Spacer(modifier = Modifier.height(6.dp))
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(10.dp))
                                .clickable { viewModel.toggleFreeSectionExpanded() }
                                .padding(vertical = 8.dp),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                text = "Free Yedek Hesaplar (${uiState.freeAccounts.size})",
                                style = AgyTypography.label,
                                color = colors.textSecondary,
                            )
                            Icon(
                                imageVector = if (uiState.freeSectionExpanded) {
                                    Icons.Rounded.ExpandLess
                                } else {
                                    Icons.Rounded.ExpandMore
                                },
                                contentDescription = null,
                                tint = colors.textMuted,
                            )
                        }
                    }

                    if (uiState.freeSectionExpanded) {
                        items(uiState.freeAccounts, key = { "free_${it.email}" }) { account ->
                            AccountQuotaCard(
                                account = account,
                                enabled = !uiState.isMutating,
                                onSelect = { viewModel.switchToAccount(account.email) },
                            )
                        }
                    }
                }
            }

            HorizontalDivider(color = colors.border, thickness = 1.dp)

            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 18.dp, vertical = 12.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                OutlinedButton(
                    onClick = viewModel::refresh,
                    enabled = !uiState.isLoading && !uiState.isMutating,
                    modifier = Modifier.weight(1f),
                    shape = RoundedCornerShape(12.dp),
                    border = BorderStroke(1.dp, colors.border),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Refresh,
                        contentDescription = null,
                        tint = colors.textPrimary,
                        modifier = Modifier.size(16.dp),
                    )
                    Spacer(modifier = Modifier.width(6.dp))
                    Text("Yenile", style = AgyTypography.label, color = colors.textPrimary)
                }

                Button(
                    onClick = viewModel::nextAccount,
                    enabled = !uiState.isMutating,
                    modifier = Modifier.weight(1.4f),
                    shape = RoundedCornerShape(12.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = colors.accent,
                        contentColor = colors.onAccent,
                    ),
                ) {
                    if (uiState.isMutating) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(16.dp),
                            strokeWidth = 2.dp,
                            color = colors.onAccent,
                        )
                        Spacer(modifier = Modifier.width(6.dp))
                        Text("Geçiliyor...", style = AgyTypography.label)
                    } else {
                        Icon(
                            imageVector = Icons.Rounded.SkipNext,
                            contentDescription = null,
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(modifier = Modifier.width(6.dp))
                        Text("Sonraki Hesaba Geç", style = AgyTypography.label)
                    }
                }
            }
        }
    }
}

@Composable
private fun AutoSwapStatusCard(autoSwap: AutoSwapStatus) {
    val colors = AgyTheme.colors
    val isCircuitOpen = autoSwap.circuitOpen
    val tint = when {
        isCircuitOpen -> colors.error
        autoSwap.enabled -> colors.success
        else -> colors.textMuted
    }
    val statusText = when {
        isCircuitOpen -> "Devre kesici açık: ${autoSwap.circuitReason.ifBlank { "Kota veya geçiş sınırı" }}"
        autoSwap.enabled -> "Otomatik geçiş aktif (${autoSwap.mode.ifBlank { "auto" }})"
        else -> "Otomatik geçiş kapalı"
    }

    Surface(
        shape = RoundedCornerShape(12.dp),
        color = colors.surfaceSecondary,
        border = BorderStroke(
            1.dp,
            if (isCircuitOpen) colors.error.copy(alpha = 0.5f) else colors.border,
        ),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 12.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Icon(
                imageVector = if (isCircuitOpen) Icons.Rounded.WarningAmber else Icons.Rounded.AutoMode,
                contentDescription = null,
                tint = tint,
                modifier = Modifier.size(18.dp),
            )
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(2.dp)) {
                Text(
                    text = statusText,
                    style = AgyTypography.bodyMedium,
                    color = colors.textPrimary,
                )
                val meta = buildList {
                    if (autoSwap.maxSwapsPerHour > 0) {
                        add("Saatlik: ${autoSwap.swaps1h}/${autoSwap.maxSwapsPerHour}")
                    }
                    if (autoSwap.maxSwapsPerDay > 0) {
                        add("Günlük: ${autoSwap.swaps24h}/${autoSwap.maxSwapsPerDay}")
                    }
                    if (autoSwap.dwellRemainingSeconds > 0) {
                        add("Bekleme: ${autoSwap.dwellRemainingSeconds}s")
                    }
                }.joinToString(" · ")
                if (meta.isNotEmpty()) {
                    Text(
                        text = meta,
                        style = AgyTypography.caption,
                        color = colors.textMuted,
                    )
                }
            }
        }
    }
}

@Composable
private fun AccountQuotaCard(
    account: AccountDisplayItem,
    enabled: Boolean,
    onSelect: () -> Unit,
) {
    val colors = AgyTheme.colors
    val borderColor = if (account.active) colors.accent else colors.border
    val percent = (account.minRemainingFraction * 100f).roundToInt()
    val resetCountdown = QuotaUiMapper.formatResetCountdown(account.earliestResetAt)

    Surface(
        onClick = onSelect,
        enabled = enabled && !account.active,
        shape = RoundedCornerShape(14.dp),
        color = if (account.active) colors.surfaceSecondary else colors.background,
        border = BorderStroke(if (account.active) 1.5.dp else 1.dp, borderColor),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(12.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    modifier = Modifier.weight(1f),
                ) {
                    Box(
                        modifier = Modifier
                            .size(9.dp)
                            .clip(CircleShape)
                            .background(
                                when {
                                    account.active -> colors.success
                                    account.isPro -> colors.accent
                                    else -> colors.textMuted
                                }
                            ),
                    )
                    Column(modifier = Modifier.weight(1f)) {
                        Text(
                            text = account.displayEmail.ifBlank { account.name },
                            style = AgyTypography.bodyMedium,
                            fontWeight = FontWeight.SemiBold,
                            color = colors.textPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        val subtitle = buildList {
                            add(account.tierName)
                            if (resetCountdown.isNotBlank()) add("Sıfırlanma: $resetCountdown")
                        }.joinToString(" · ")
                        Text(
                            text = subtitle,
                            style = AgyTypography.caption,
                            color = colors.textMuted,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }

                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (account.active) {
                        Surface(
                            shape = RoundedCornerShape(999.dp),
                            color = colors.success.copy(alpha = 0.16f),
                        ) {
                            Row(
                                modifier = Modifier.padding(horizontal = 8.dp, vertical = 3.dp),
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(4.dp),
                            ) {
                                Icon(
                                    imageVector = Icons.Rounded.CheckCircle,
                                    contentDescription = null,
                                    tint = colors.success,
                                    modifier = Modifier.size(13.dp),
                                )
                                Text(
                                    text = "Aktif",
                                    style = AgyTypography.caption,
                                    color = colors.success,
                                )
                            }
                        }
                    } else if (account.isRecommended) {
                        Surface(
                            shape = RoundedCornerShape(999.dp),
                            color = colors.accent.copy(alpha = 0.16f),
                        ) {
                            Text(
                                text = "Önerilen",
                                style = AgyTypography.caption,
                                color = colors.accent,
                                modifier = Modifier.padding(horizontal = 8.dp, vertical = 3.dp),
                            )
                        }
                    }

                    Text(
                        text = "%$percent",
                        style = AgyTypography.codeMedium,
                        fontWeight = FontWeight.SemiBold,
                        color = colors.textPrimary,
                    )
                }
            }

            QuotaCanvasGauge(
                fraction = account.minRemainingFraction,
                isPro = account.isPro,
                modifier = Modifier
                    .fillMaxWidth()
                    .height(8.dp),
            )

            AnimatedVisibility(visible = account.groups.isNotEmpty()) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    account.groups.take(3).forEach { grp ->
                        val grpMin = grp.buckets.minOfOrNull { it.remainingFraction.toFloat() }
                            ?.coerceIn(0f, 1f)
                            ?: 1f
                        val grpPct = (grpMin * 100f).roundToInt()
                        Surface(
                            shape = RoundedCornerShape(6.dp),
                            color = colors.surface,
                            border = BorderStroke(1.dp, colors.border),
                        ) {
                            Text(
                                text = "${grp.name.ifBlank { grp.id }}: %$grpPct",
                                style = AgyTypography.caption,
                                color = colors.textSecondary,
                                modifier = Modifier.padding(horizontal = 7.dp, vertical = 3.dp),
                            )
                        }
                    }
                }
            }
        }
    }
}
