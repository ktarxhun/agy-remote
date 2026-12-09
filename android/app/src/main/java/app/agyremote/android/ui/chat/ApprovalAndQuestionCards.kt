package app.agyremote.android.ui.chat

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.expandVertically
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.shrinkVertically
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.rounded.HelpOutline
import androidx.compose.material.icons.automirrored.rounded.Send
import androidx.compose.material.icons.rounded.Shield
import androidx.compose.material.icons.rounded.SwapHoriz
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FilterChipDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import app.agyremote.android.net.PermissionDecision
import app.agyremote.android.ui.theme.AgyTheme
import app.agyremote.android.ui.theme.AgyTypography

/**
 * Pinned host placed directly above the floating composer for interactive
 * permission approvals, swap-retry confirmations, and agent questions.
 */
@Composable
fun ApprovalAndQuestionHost(
    pendingPermission: PendingPermissionUi?,
    pendingSwapConfirm: PendingSwapConfirmUi?,
    pendingQuestion: PendingQuestionUi?,
    onRespondPermission: (String) -> Unit,
    onConfirmSwapRetry: (Boolean) -> Unit,
    onRespondQuestion: (String, String?) -> Unit,
    modifier: Modifier = Modifier,
) {
    Column(
        modifier = modifier
            .fillMaxWidth()
            .padding(horizontal = 12.dp, vertical = 6.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        AnimatedVisibility(
            visible = pendingPermission != null,
            enter = fadeIn() + expandVertically(),
            exit = fadeOut() + shrinkVertically(),
        ) {
            pendingPermission?.let { perm ->
                PermissionApprovalCard(
                    pending = perm,
                    onDecision = onRespondPermission,
                )
            }
        }

        AnimatedVisibility(
            visible = pendingSwapConfirm != null,
            enter = fadeIn() + expandVertically(),
            exit = fadeOut() + shrinkVertically(),
        ) {
            pendingSwapConfirm?.let { swap ->
                SwapRetryConfirmCard(
                    pending = swap,
                    onConfirm = onConfirmSwapRetry,
                )
            }
        }

        AnimatedVisibility(
            visible = pendingQuestion != null,
            enter = fadeIn() + expandVertically(),
            exit = fadeOut() + shrinkVertically(),
        ) {
            pendingQuestion?.let { q ->
                AgentQuestionCard(
                    pending = q,
                    onAnswer = onRespondQuestion,
                )
            }
        }
    }
}

@Composable
fun PermissionApprovalCard(
    pending: PendingPermissionUi,
    onDecision: (String) -> Unit,
) {
    val colors = AgyTheme.colors
    Surface(
        shape = RoundedCornerShape(16.dp),
        color = colors.surface,
        border = BorderStroke(1.5.dp, colors.approvalAmber),
        shadowElevation = 6.dp,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Icon(
                        imageVector = Icons.Rounded.Shield,
                        contentDescription = null,
                        tint = colors.approvalAmber,
                        modifier = Modifier.size(18.dp),
                    )
                    Text(
                        text = "İzin Gerekli",
                        style = AgyTypography.label,
                        fontWeight = FontWeight.SemiBold,
                        color = colors.approvalAmber,
                    )
                }
                Surface(
                    shape = RoundedCornerShape(999.dp),
                    color = colors.surfaceSecondary,
                ) {
                    Text(
                        text = pending.kind.uppercase(),
                        style = AgyTypography.codeSmall,
                        color = colors.textSecondary,
                        modifier = Modifier.padding(horizontal = 8.dp, vertical = 2.dp),
                    )
                }
            }

            Text(
                text = pending.title,
                style = AgyTypography.bodyMedium,
                fontWeight = FontWeight.Medium,
                color = colors.textPrimary,
            )

            if (pending.commandOrTarget.isNotBlank()) {
                Box(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(10.dp))
                        .background(colors.background)
                        .border(1.dp, colors.border, RoundedCornerShape(10.dp))
                        .horizontalScroll(rememberScrollState())
                        .padding(horizontal = 10.dp, vertical = 8.dp),
                ) {
                    Text(
                        text = pending.commandOrTarget,
                        style = AgyTypography.codeSmall,
                        color = colors.textPrimary,
                    )
                }
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedButton(
                    onClick = { onDecision(PermissionDecision.DENY) },
                    shape = RoundedCornerShape(10.dp),
                    border = BorderStroke(1.dp, colors.error.copy(alpha = 0.6f)),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 8.dp),
                ) {
                    Text("Reddet", style = AgyTypography.label, color = colors.error)
                }
                OutlinedButton(
                    onClick = { onDecision(PermissionDecision.ALLOW_ONCE) },
                    shape = RoundedCornerShape(10.dp),
                    border = BorderStroke(1.dp, colors.border),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 8.dp),
                    modifier = Modifier.weight(1f),
                ) {
                    Text("Bir Kez İzin Ver", style = AgyTypography.label, color = colors.textPrimary)
                }
                Button(
                    onClick = { onDecision(PermissionDecision.ALLOW_SESSION) },
                    shape = RoundedCornerShape(10.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = colors.accent,
                        contentColor = colors.onAccent,
                    ),
                    contentPadding = PaddingValues(horizontal = 12.dp, vertical = 8.dp),
                    modifier = Modifier.weight(1f),
                ) {
                    Text("Oturumda İzin Ver", style = AgyTypography.label)
                }
            }
        }
    }
}

@Composable
fun SwapRetryConfirmCard(
    pending: PendingSwapConfirmUi,
    onConfirm: (Boolean) -> Unit,
) {
    val colors = AgyTheme.colors
    Surface(
        shape = RoundedCornerShape(16.dp),
        color = colors.surface,
        border = BorderStroke(1.5.dp, colors.approvalAmber),
        shadowElevation = 6.dp,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Icon(
                    imageVector = Icons.Rounded.SwapHoriz,
                    contentDescription = null,
                    tint = colors.approvalAmber,
                    modifier = Modifier.size(18.dp),
                )
                Text(
                    text = "Hesap Geçişi Onayı",
                    style = AgyTypography.label,
                    fontWeight = FontWeight.SemiBold,
                    color = colors.approvalAmber,
                )
            }

            Text(
                text = pending.message,
                style = AgyTypography.bodyMedium,
                color = colors.textPrimary,
            )

            if (pending.toAccount.isNotBlank()) {
                Text(
                    text = "Hedef hesap: ${pending.toAccount}",
                    style = AgyTypography.codeSmall,
                    color = colors.textSecondary,
                )
            }

            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                OutlinedButton(
                    onClick = { onConfirm(false) },
                    shape = RoundedCornerShape(10.dp),
                    border = BorderStroke(1.dp, colors.border),
                    modifier = Modifier.weight(1f),
                ) {
                    Text("İptal", style = AgyTypography.label, color = colors.textSecondary)
                }
                Button(
                    onClick = { onConfirm(true) },
                    shape = RoundedCornerShape(10.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = colors.accent,
                        contentColor = colors.onAccent,
                    ),
                    modifier = Modifier.weight(1.4f),
                ) {
                    Text("Yeni Hesapla Devam Et", style = AgyTypography.label)
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun AgentQuestionCard(
    pending: PendingQuestionUi,
    onAnswer: (String, String?) -> Unit,
) {
    val colors = AgyTheme.colors
    var replyText by remember(pending.requestId) { mutableStateOf("") }

    Surface(
        shape = RoundedCornerShape(16.dp),
        color = colors.surface,
        border = BorderStroke(1.5.dp, colors.accent),
        shadowElevation = 6.dp,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            modifier = Modifier.padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                Icon(
                    imageVector = Icons.AutoMirrored.Rounded.HelpOutline,
                    contentDescription = null,
                    tint = colors.accent,
                    modifier = Modifier.size(18.dp),
                )
                Text(
                    text = "Ajan Yanıt Bekliyor",
                    style = AgyTypography.label,
                    fontWeight = FontWeight.SemiBold,
                    color = colors.accent,
                )
            }

            Text(
                text = pending.message,
                style = AgyTypography.bodyMedium,
                color = colors.textPrimary,
            )

            if (pending.options.isNotEmpty()) {
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    pending.options.forEach { option ->
                        FilterChip(
                            selected = false,
                            onClick = { onAnswer(option.label, option.value) },
                            label = {
                                Text(
                                    text = option.label,
                                    style = AgyTypography.label,
                                )
                            },
                            colors = FilterChipDefaults.filterChipColors(
                                containerColor = colors.surfaceSecondary,
                                labelColor = colors.textPrimary,
                            ),
                            border = FilterChipDefaults.filterChipBorder(
                                enabled = true,
                                selected = false,
                                borderColor = colors.border,
                            ),
                        )
                    }
                }
            }

            if (pending.allowFreeText) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    OutlinedTextField(
                        value = replyText,
                        onValueChange = { replyText = it },
                        modifier = Modifier.weight(1f),
                        singleLine = true,
                        placeholder = {
                            Text(
                                text = "Yanıtınızı yazın...",
                                style = AgyTypography.bodyMedium,
                                color = colors.textMuted,
                            )
                        },
                        textStyle = AgyTypography.bodyMedium,
                        shape = RoundedCornerShape(10.dp),
                        colors = OutlinedTextFieldDefaults.colors(
                            focusedBorderColor = colors.accent,
                            unfocusedBorderColor = colors.border,
                            focusedTextColor = colors.textPrimary,
                            unfocusedTextColor = colors.textPrimary,
                        ),
                    )
                    Button(
                        onClick = { onAnswer(replyText, null) },
                        enabled = replyText.isNotBlank(),
                        shape = RoundedCornerShape(10.dp),
                        colors = ButtonDefaults.buttonColors(
                            containerColor = colors.accent,
                            contentColor = colors.onAccent,
                        ),
                        contentPadding = PaddingValues(horizontal = 14.dp, vertical = 14.dp),
                    ) {
                        Icon(
                            imageVector = Icons.AutoMirrored.Rounded.Send,
                            contentDescription = "Yanıtla",
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(modifier = Modifier.width(4.dp))
                        Text("Yanıtla", style = AgyTypography.label)
                    }
                }
            }
        }
    }
}
