package company.duit.app.ui

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.core.FastOutSlowInEasing
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.scale
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.LinkAnnotation
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextLinkStyles
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.text.withStyle
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import company.duit.app.R
import company.duit.app.ui.theme.DuitCard
import company.duit.app.ui.theme.DuitEmerald
import company.duit.app.ui.theme.DuitHairline
import company.duit.app.ui.theme.DuitSky
import company.duit.app.ui.theme.DuitSurfaceElevated
import company.duit.app.ui.theme.DuitTextMuted
import company.duit.app.ui.theme.DuitTextPrimary
import kotlinx.coroutines.delay
import kotlin.math.PI
import kotlin.math.sin

@Composable
fun DuitMascotAvatar(
    size: Dp = 28.dp,
    breathing: Boolean = false,
    modifier: Modifier = Modifier
) {
    val scale = if (breathing) {
        val inf = rememberInfiniteTransition(label = "mascot_breathe")
        val s by inf.animateFloat(
            initialValue = 1.0f,
            targetValue = 1.06f,
            animationSpec = infiniteRepeatable(
                animation = tween(1800, easing = FastOutSlowInEasing),
                repeatMode = RepeatMode.Reverse
            ),
            label = "mascot_scale"
        )
        s
    } else 1.0f

    Box(
        modifier = modifier
            .size(size)
            .scale(scale)
            .clip(CircleShape)
            .background(Color(0xFFF6F6F2))
            .border(0.75.dp, DuitHairline, CircleShape),
        contentAlignment = Alignment.Center
    ) {
        Image(
            painter = painterResource(id = R.drawable.duit_mascot),
            contentDescription = "DUIT Mascot",
            contentScale = ContentScale.Fit,
            modifier = Modifier
                .size(size * 0.92f)
                .padding(1.dp)
        )
    }
}

@Composable
fun DuitWordmark(
    height: Dp = 20.dp,
    modifier: Modifier = Modifier
) {
    Image(
        painter = painterResource(id = R.drawable.duit_wordmark_light),
        contentDescription = "duit",
        contentScale = ContentScale.FillHeight,
        modifier = modifier.height(height)
    )
}

/**
 * ChatGPT / Muse-style animated typing & reasoning indicator:
 * - Soft breathing emerald glow around the mascot avatar
 * - 3 phase-shifted sine-wave fluid dots
 * - Apple-style shimmering cross-fading live status phrase ("Thinking", "Checking Gmail", etc.)
 */
@Composable
fun DuitThinkingIndicator(
    statusLabel: String,
    modifier: Modifier = Modifier
) {
    val infinite = rememberInfiniteTransition(label = "chatgpt_dots")
    val phase by infinite.animateFloat(
        initialValue = 0f,
        targetValue = (2f * PI).toFloat(),
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1200, easing = LinearEasing),
            repeatMode = RepeatMode.Restart
        ),
        label = "dot_phase"
    )
    val shimmer by infinite.animateFloat(
        initialValue = 0f,
        targetValue = 400f,
        animationSpec = infiniteRepeatable(
            animation = tween(durationMillis = 1500, easing = LinearEasing),
            repeatMode = RepeatMode.Restart
        ),
        label = "shimmer_x"
    )

    Row(
        modifier = modifier.padding(vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically
    ) {
        DuitMascotAvatar(size = 26.dp, breathing = true)
        Spacer(modifier = Modifier.width(10.dp))

        Row(
            modifier = Modifier
                .clip(RoundedCornerShape(18.dp))
                .background(DuitSurfaceElevated)
                .border(0.6.dp, DuitHairline, RoundedCornerShape(18.dp))
                .padding(horizontal = 13.dp, vertical = 9.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp)
        ) {
            // Fluid 3-dot wave (ChatGPT / iOS Messages / Muse feel)
            Row(
                horizontalArrangement = Arrangement.spacedBy(4.dp),
                verticalAlignment = Alignment.CenterVertically
            ) {
                for (i in 0 until 3) {
                    val wave = ((sin(phase - i * 0.85f) + 1f) / 2f)
                    val dotScale = 0.72f + 0.42f * wave
                    val dotAlpha = 0.35f + 0.65f * wave
                    val yOffset = (-2.2f * wave).dp
                    Box(
                        modifier = Modifier
                            .offset(y = yOffset)
                            .size(6.5.dp)
                            .scale(dotScale)
                            .alpha(dotAlpha)
                            .clip(CircleShape)
                            .background(if (i == 1) DuitEmerald else DuitTextPrimary)
                    )
                }
            }

            AnimatedContent(
                targetState = statusLabel.ifBlank { "Typing" },
                transitionSpec = { fadeIn(tween(150)) togetherWith fadeOut(tween(100)) },
                label = "thinking_label"
            ) { label ->
                Text(
                    text = label,
                    style = MaterialTheme.typography.labelLarge.copy(
                        brush = Brush.linearGradient(
                            colors = listOf(
                                DuitTextMuted,
                                DuitTextPrimary,
                                DuitTextMuted
                            ),
                            start = Offset(shimmer - 140f, 0f),
                            end = Offset(shimmer, 0f)
                        )
                    )
                )
            }
        }
    }
}

/**
 * Progressively glides newly received assistant messages onto screen (60fps, ~400-750ms cap)
 * with a pulsing ChatGPT-style dot cursor, while rendering conversation history instantaneously.
 */
@Composable
fun StreamingAssistantText(
    fullText: String,
    animateReveal: Boolean,
    onRevealComplete: () -> Unit,
    onOpenUrl: (String) -> Unit,
    modifier: Modifier = Modifier
) {
    val words = remember(fullText) {
        Regex("\\S+\\s*").findAll(fullText).map { it.value }.toList()
    }
    var visibleWordCount by remember(fullText, animateReveal) {
        mutableIntStateOf(if (!animateReveal) words.size else 0)
    }

    LaunchedEffect(fullText, animateReveal) {
        if (!animateReveal) {
            visibleWordCount = words.size
            return@LaunchedEffect
        }
        val total = words.size
        if (total == 0) {
            onRevealComplete()
            return@LaunchedEffect
        }
        // Ultra-snappy ~140ms max cascade so completed replies never feel sluggish
        val stepSize = (total / 10).coerceAtLeast(1)
        var cursor = 0
        while (cursor < total) {
            cursor = (cursor + stepSize).coerceAtMost(total)
            visibleWordCount = cursor
            delay(14L)
        }
        onRevealComplete()
    }

    val isRevealing = animateReveal && visibleWordCount < words.size
    val displayText = if (!isRevealing) {
        fullText
    } else {
        words.take(visibleWordCount).joinToString("")
    }

    val annotated = remember(displayText, isRevealing) {
        parseDuitMarkdown(
            input = displayText,
            showTrailingDot = isRevealing,
            linkColor = DuitSky,
            codeBg = DuitCard,
            onOpenUrl = onOpenUrl
        )
    }

    Text(
        text = annotated,
        style = MaterialTheme.typography.bodyLarge.copy(color = DuitTextPrimary),
        modifier = modifier
    )
}

fun parseDuitMarkdown(
    input: String,
    showTrailingDot: Boolean = false,
    linkColor: Color = DuitSky,
    codeBg: Color = DuitCard,
    onOpenUrl: (String) -> Unit = {}
): AnnotatedString {
    val normalizedLines = input
        .replace("\r\n", "\n")
        .lines()
        .map { line ->
            val trimmed = line.trimStart()
            when {
                trimmed.startsWith("### ") -> "**" + trimmed.removePrefix("### ").trim() + "**"
                trimmed.startsWith("## ") -> "**" + trimmed.removePrefix("## ").trim() + "**"
                trimmed.startsWith("# ") -> "**" + trimmed.removePrefix("# ").trim() + "**"
                trimmed.startsWith("- ") -> "• " + trimmed.removePrefix("- ")
                trimmed.startsWith("* ") -> "• " + trimmed.removePrefix("* ")
                else -> line
            }
        }
    val text = normalizedLines.joinToString("\n")

    val tokenRegex = Regex(
        """(https?://[^\s)\]>]+)|(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\*[^*\n]+\*)|(_[^_\n]+_)"""
    )

    return buildAnnotatedString {
        var idx = 0
        for (match in tokenRegex.findAll(text)) {
            if (match.range.first > idx) {
                append(text.substring(idx, match.range.first))
            }
            val token = match.value
            when {
                match.groups[1] != null -> {
                    pushLink(
                        LinkAnnotation.Url(
                            url = token,
                            styles = TextLinkStyles(
                                style = SpanStyle(
                                    color = linkColor,
                                    textDecoration = TextDecoration.Underline,
                                    fontWeight = FontWeight.Medium
                                )
                            ),
                            linkInteractionListener = { onOpenUrl(token) }
                        )
                    )
                    append(token)
                    pop()
                }
                match.groups[2] != null -> {
                    withStyle(
                        SpanStyle(
                            fontFamily = FontFamily.Monospace,
                            fontSize = 13.5.sp,
                            background = codeBg,
                            color = Color(0xFFE2E8F0)
                        )
                    ) {
                        append(" ${token.removeSurrounding("`")} ")
                    }
                }
                match.groups[3] != null -> {
                    withStyle(SpanStyle(fontWeight = FontWeight.SemiBold, color = Color.White)) {
                        append(token.removeSurrounding("**"))
                    }
                }
                match.groups[4] != null -> {
                    withStyle(SpanStyle(fontWeight = FontWeight.SemiBold, color = Color.White)) {
                        append(token.removeSurrounding("*"))
                    }
                }
                match.groups[5] != null -> {
                    withStyle(SpanStyle(fontStyle = FontStyle.Italic, color = Color(0xFFDDE3EC))) {
                        append(token.removeSurrounding("_"))
                    }
                }
            }
            idx = match.range.last + 1
        }
        if (idx < text.length) {
            append(text.substring(idx))
        }
        if (showTrailingDot) {
            withStyle(SpanStyle(color = DuitEmerald, fontWeight = FontWeight.Bold)) {
                append(" ●")
            }
        }
    }
}
