package com.godex.wear.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.wear.compose.foundation.lazy.ScalingLazyColumn
import androidx.wear.compose.foundation.lazy.items
import androidx.wear.compose.foundation.lazy.rememberScalingLazyListState
import androidx.wear.compose.material.MaterialTheme
import androidx.wear.compose.material.Text
import com.godex.wear.R
import com.godex.wear.data.WatchSessionDetail
import kotlinx.coroutines.delay

/**
 * Task detail (mockup 05): progress, the plan, and the two controls that
 * actually matter on a wrist — stop, or go back.
 *
 * Every number shown here comes from the node: the step list is the agent's own
 * todo list and the elapsed time is derived from the turn's start timestamp. The
 * screen deliberately does not estimate a percentage from anything else — an
 * invented progress bar is worse than no progress bar, because it trains the
 * user to trust a number that means nothing.
 */
@Composable
fun SessionDetailScreen(
    detail: WatchSessionDetail?,
    sessionId: String,
    loading: Boolean,
    onStop: () -> Unit,
    onBack: () -> Unit,
    onTalk: () -> Unit,
    speaking: Boolean = false,
    onSpeak: () -> Unit = {},
    /** Opens the multi-turn conversation (see HistoryScreen). */
    onHistory: () -> Unit = {},
    /** The reply being read in full, already fetched by the caller. */
    fullText: WatchViewModel.FullText? = null,
    /**
     * Requests the uncut reply at [index].
     *
     * The preview here is a 120-rune summary or a 140-rune cut, so the text in
     * hand is never the whole reply. Only the node still has it.
     */
    onOpenFullText: (index: Int, fallback: String, turnId: String?) -> Unit = { _, _, _ -> },
    onCloseFullText: () -> Unit = {},
) {
    val listState = rememberScalingLazyListState()


    // Needed by elapsedSince, which is not @Composable: it ticks inside LaunchedEffect.
    val context = androidx.compose.ui.platform.LocalContext.current

    // Elapsed time ticks locally once per second. The server sends one start
    // timestamp rather than a counter, so a watch that wakes up mid-run still
    // shows the right value without polling for it.
    var elapsed by remember(detail?.startedAt) { mutableStateOf("") }
    LaunchedEffect(detail?.startedAt, detail?.running) {
        val started = detail?.startedAt
        if (started.isNullOrBlank()) {
            elapsed = ""
            return@LaunchedEffect
        }
        while (true) {
            elapsed = elapsedSince(context, started)
            delay(1000)
        }
    }

    // Full-text reader. Rendered instead of the list rather than over it: a
    // scrollable overlay on top of a scrollable list makes it ambiguous which one
    // a rotary turn should move.
    val openText = fullText
    if (openText != null) {
        FullTextScreen(
            text = openText.text,
            truncated = openText.truncated,
            onBack = onCloseFullText,
        )
    } else {
        FullTextBody(
            listState = listState,
            detail = detail,
            sessionId = sessionId,
            loading = loading,
            onStop = onStop,
            onBack = onBack,
            onTalk = onTalk,
            speaking = speaking,
            onSpeak = onSpeak,
            elapsed = elapsed,
            onOpenFullText = onOpenFullText,
            onHistory = onHistory,
        )
    }
}

@Composable
private fun FullTextBody(
    listState: androidx.wear.compose.foundation.lazy.ScalingLazyListState,
    detail: WatchSessionDetail?,
    sessionId: String,
    loading: Boolean,
    onStop: () -> Unit,
    onBack: () -> Unit,
    onTalk: () -> Unit,
    speaking: Boolean,
    onSpeak: () -> Unit,
    elapsed: String,
    onOpenFullText: (index: Int, fallback: String, turnId: String?) -> Unit,
    onHistory: () -> Unit,
) {
    ScalingLazyColumn(
        state = listState,
        // See rememberGodexRotaryBehavior: the default behaviour crashes on
        // watches without GMS.
        rotaryScrollableBehavior = rememberGodexRotaryBehavior(listState),
        modifier = Modifier.fillMaxSize(),
    ) {
        item {
            val running = detail?.running == true
            ScreenTitle(
                stringResource(R.string.detail_title),
                if (running) stringResource(R.string.common_running)
                else stringResource(R.string.common_idle),
            )
        }

        if (detail == null) {
            item {
                MessageBlock(
                    title = if (loading) stringResource(R.string.common_loading)
                    else stringResource(R.string.detail_unreadable),
                    detail = if (loading) null else stringResource(R.string.detail_unreadable_detail),
                )
            }
        }

        detail?.let { d ->
            // Progress: only rendered when the agent actually published a plan.
            if (d.hasSteps) {
                item {
                    Column(modifier = Modifier.fillMaxWidth()) {
                        Text(
                            text = "${d.progressPercent}%",
                            style = MaterialTheme.typography.display3,
                            color = GodexColors.Accent,
                            textAlign = TextAlign.Center,
                            modifier = Modifier.fillMaxWidth(),
                        )
                        Text(
                            text = stringResource(R.string.detail_steps, d.stepDone, d.stepTotal),
                            style = MaterialTheme.typography.caption1,
                            color = GodexColors.TextSecondary,
                            textAlign = TextAlign.Center,
                            modifier = Modifier.fillMaxWidth(),
                        )
                        Spacer(Modifier.height(4.dp))
                        ProgressBar(percent = d.progressPercent)
                    }
                }
            }

            item {
                Column(modifier = Modifier.fillMaxWidth()) {
                    // Prefer the node's shortened reply (B4) and fall back to the raw
                    // preview: an older node does not send reply_summary, and the
                    // screen must still show something in that case.
                    val title = (d.replySummary?.takeIf { it.isNotBlank() }
                        ?: d.lastMessage?.text?.takeIf { it.isNotBlank() })
                    // Whatever `title` holds is a preview, not the reply: reply_summary
                    // is a 120-rune shaping and last_message a 140-rune cut. Opening
                    // "full text" therefore has to fetch the message itself, so this is
                    // the index to ask for — never the preview string.
                    val fullTextIndex = d.replyIndex.takeIf { it >= 0 }
                        ?: d.lastMessage?.index?.takeIf { it >= 0 }
                        ?: -1
                    if (title != null) {
                        Text(
                            text = title,
                            style = MaterialTheme.typography.body1,
                            color = GodexColors.TextPrimary,
                            maxLines = 3,
                            overflow = TextOverflow.Ellipsis,
                            textAlign = TextAlign.Center,
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable { onOpenFullText(fullTextIndex, title, d.replyTurnId) },
                        )
                        // Only offered when there is actually more to see: a
                        // "read full text" hint on a 2-line reply opens a screen
                        // identical to what the user is already looking at.
                        if (title.length > FullTextHintThreshold) {
                            Text(
                                text = stringResource(R.string.detail_open_full_text),
                                style = MaterialTheme.typography.caption1,
                                color = GodexColors.Accent,
                                textAlign = TextAlign.Center,
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .clickable { onOpenFullText(fullTextIndex, title, d.replyTurnId) },
                            )
                        }
                        Spacer(Modifier.height(4.dp))
                    }
                    val tool = d.currentTool
                    if (!tool.isNullOrBlank()) {
                        StatusDot(
                            color = GodexColors.Accent,
                            label = stringResource(R.string.detail_current_tool, tool),
                        )
                    } else {
                        StatusDot(
                            color = if (d.running) GodexColors.Accent else GodexColors.TextMuted,
                            label = if (d.running) stringResource(R.string.detail_executing)
                            else stringResource(R.string.common_idle),
                        )
                    }
                    if (elapsed.isNotEmpty()) {
                        Spacer(Modifier.height(2.dp))
                        Text(
                            text = stringResource(R.string.detail_elapsed, elapsed),
                            style = MaterialTheme.typography.caption1,
                            color = GodexColors.TextMuted,
                            textAlign = TextAlign.Center,
                            modifier = Modifier.fillMaxWidth(),
                        )
                    }
                }
            }

            if (d.hasSteps) {
                item {
                    Text(
                        text = stringResource(R.string.detail_plan),
                        style = MaterialTheme.typography.caption1,
                        color = GodexColors.TextSecondary,
                        textAlign = TextAlign.Center,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                items(d.steps) { step ->
                    StepRow(
                        content = step.content,
                        marker = if (step.isDone) "●" else if (step.isActive) "◐" else "○",
                        color = when {
                            step.isDone -> GodexColors.Accent
                            step.isActive -> GodexColors.Attention
                            else -> GodexColors.TextMuted
                        },
                    )
                }
            }

            // What the agent has actually been doing (mockup 05). Ordered and
            // bounded by the server; the wrist shows a few lines rather than
            // inventing a summary of its own.
            if (d.recentTools.isNotEmpty()) {
                item {
                    Spacer(Modifier.height(4.dp))
                    Text(
                        text = stringResource(R.string.detail_recent_tools),
                        style = MaterialTheme.typography.caption1,
                        color = GodexColors.TextSecondary,
                        textAlign = TextAlign.Center,
                        modifier = Modifier.fillMaxWidth(),
                    )
                }
                items(d.recentTools) { tool ->
                    ToolRow(tool)
                }
            }

            item {
                Spacer(Modifier.height(6.dp))
                Column(
                    modifier = Modifier.fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(ChipSpacing),
                ) {
                    // Stop is only offered when there is something to stop; a
                    // permanently visible dead button is worse than none.
                    if (d.hasRunningTurn) {
                        RoundAction(
                            label = stringResource(R.string.detail_stop),
                            color = GodexColors.Danger,
                            onClick = onStop,
                        )
                    } else {
                        RoundAction(
                            label = stringResource(R.string.home_talk),
                            enabled = sessionId.isNotEmpty(),
                            onClick = onTalk,
                        )
                    }
                    // Multiple turns are usually why the user picks the watch back
                    // up: the detail only shows the newest reply, so the earlier
                    // context is otherwise unreachable from the wrist. Enabled
                    // whenever a session is selected — an empty history is answered
                    // by the history screen itself, which reads better than a dead
                    // button.
                    SmallAction(
                        label = stringResource(R.string.detail_history),
                        onClick = onHistory,
                        enabled = sessionId.isNotEmpty(),
                        modifier = Modifier.fillMaxWidth(),
                    )
                    // Read the reply back (B7). Enabled only when there is a reply
                    // to speak, so a tap is never a dead end; while speaking the same
                    // control stops playback instead of stacking a second clip.
                    val canSpeak = !d.replySummary.isNullOrBlank() || !d.lastMessage?.text.isNullOrBlank()
                    SmallAction(
                        label = if (speaking) stringResource(R.string.detail_stop_speak)
                        else stringResource(R.string.detail_speak),
                        onClick = onSpeak,
                        enabled = speaking || canSpeak,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    SmallAction(
                        stringResource(R.string.common_back),
                        onBack,
                        Modifier.fillMaxWidth(),
                    )
                }
            }
        }

        if (detail == null && !loading) {
            item {
                Spacer(Modifier.height(6.dp))
                SmallAction(
                    stringResource(R.string.common_back),
                    onBack,
                    Modifier.fillMaxWidth(),
                )
            }
        }
    }
}

/**
 * Read a long reply in full.
 *
 * Scrollable rather than paginated: a reply can be any length, and paging would
 * need a "next" tap per screenful on a display that already struggles for room.
 *
 * [truncated] reports that even this full text hit the server's safety cap. It is
 * stated plainly rather than left to a trailing ellipsis, because the whole point
 * of this screen is to be the place where a cut reply stops being cut: silently
 * ending mid-sentence here would read as the reply's real ending.
 *
 * Selection is deliberately not enabled — Wear has no clipboard affordance worth
 * the gesture conflicts it introduces on a list-free screen.
 */
@Composable
internal fun FullTextScreen(text: String, truncated: Boolean = false, onBack: () -> Unit) {
    RoundScreen {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState()),
            horizontalAlignment = androidx.compose.ui.Alignment.CenterHorizontally,
        ) {
            ScreenTitle(
                stringResource(R.string.detail_full_text_title),
                stringResource(R.string.detail_full_text_hint),
            )
            Spacer(Modifier.height(6.dp))
            Text(
                text = text,
                style = MaterialTheme.typography.body1,
                color = GodexColors.TextPrimary,
                textAlign = TextAlign.Center,
                modifier = Modifier.fillMaxWidth(),
            )
            if (truncated) {
                Spacer(Modifier.height(4.dp))
                Text(
                    text = stringResource(R.string.detail_full_text_capped),
                    style = MaterialTheme.typography.caption1,
                    color = GodexColors.TextMuted,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.fillMaxWidth(),
                )
            }
            Spacer(Modifier.height(10.dp))
            SmallAction(stringResource(R.string.common_back), onBack, Modifier.fillMaxWidth())
        }
    }
}

/**
 * Roughly the length at which the 3-line preview certainly truncates.
 *
 * A conservative number on purpose: it decides whether to advertise "点按查看全文",
 * and showing that hint on a reply already fully visible would open a screen with
 * nothing new on it.
 */
private const val FullTextHintThreshold = 60

/** One plan entry: marker + text, wrapped so long steps stay readable. */
@Composable
private fun StepRow(content: String, marker: String, color: Color) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.Start,
    ) {
        Text(
            text = marker,
            style = MaterialTheme.typography.caption1,
            color = color,
        )
        Spacer(Modifier.width(4.dp))
        Text(
            text = content,
            style = MaterialTheme.typography.caption1,
            color = if (color == GodexColors.TextMuted) GodexColors.TextSecondary else GodexColors.TextPrimary,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * One tool call: marker, name, and how it went.
 *
 * The outcome is drawn as a marker rather than written as a word because a wrist
 * line is narrow, and the three states that matter to a user deciding whether to
 * intervene are "working", "done" and "failed" — not the tool's own vocabulary.
 */
@Composable
private fun ToolRow(tool: com.godex.wear.data.WatchSessionDetail.ToolEvent) {
    val color = when {
        tool.timedOut || tool.failed -> GodexColors.Danger
        tool.pending -> GodexColors.Attention
        else -> GodexColors.Accent
    }
    val marker = when {
        tool.timedOut -> "⏱"
        tool.failed -> "✕"
        tool.pending -> "◐"
        else -> "●"
    }
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.Start,
    ) {
        Text(
            text = marker,
            style = MaterialTheme.typography.caption1,
            color = color,
        )
        Spacer(Modifier.width(4.dp))
        Text(
            text = buildString {
                append(tool.name)
                if (tool.pending) {
                    append(stringResource(R.string.detail_in_progress))
                } else if (tool.durationText.isNotEmpty()) {
                    append(" · ").append(tool.durationText)
                }
            },
            style = MaterialTheme.typography.caption1,
            color = if (tool.failed || tool.timedOut) GodexColors.Danger else GodexColors.TextPrimary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

/**
 * Thin horizontal progress bar.
 *
 * Drawn with two Boxes rather than a Material LinearProgressIndicator because
 * Wear Material does not ship one, and pulling a phone-sized component onto a
 * circular display costs more than it saves.
 */
@Composable
private fun ProgressBar(percent: Int) {
    val clamped = percent.coerceIn(0, 100)
    androidx.compose.foundation.layout.Box(
        modifier = Modifier
            .fillMaxWidth()
            .height(4.dp)
            .clip(RoundedCornerShape(2.dp))
            .background(GodexColors.SurfaceHigh),
    ) {
        androidx.compose.foundation.layout.Box(
            modifier = Modifier
                .fillMaxWidth(clamped / 100f)
                .height(4.dp)
                .clip(RoundedCornerShape(2.dp))
                .background(GodexColors.Accent),
        )
    }
}

/** Formats a duration as `12 min 04 s`, matching the mockup's reading order. */
internal fun elapsedSince(
    context: android.content.Context,
    startedIso: String,
    now: java.time.Instant = java.time.Instant.now(),
): String {
    val started = runCatching { java.time.Instant.parse(startedIso) }.getOrElse {
        runCatching { java.time.OffsetDateTime.parse(startedIso).toInstant() }.getOrNull()
    } ?: return ""
    val total = java.time.Duration.between(started, now).seconds.coerceAtLeast(0)
    val minutes = total / 60
    val seconds = total % 60
    return when {
        minutes >= 60 -> context.getString(R.string.time_hours_minutes, minutes / 60, minutes % 60)
        minutes > 0 -> context.getString(
            R.string.time_minutes_seconds,
            minutes,
            "%02d".format(seconds),
        )
        else -> context.getString(R.string.time_seconds, seconds)
    }
}
