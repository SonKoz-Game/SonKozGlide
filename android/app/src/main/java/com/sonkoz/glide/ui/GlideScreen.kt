package com.sonkoz.glide.ui

import androidx.compose.animation.animateColorAsState
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.State
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import com.sonkoz.glide.Phase
import com.sonkoz.glide.R
import kotlinx.coroutines.delay

@Composable
fun GlideScreen(phase: Phase, detail: String, strategy: String, since: Long, onToggle: () -> Unit) {
    Surface(modifier = Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
        Column(
            modifier = Modifier.fillMaxSize().systemBarsPadding().padding(24.dp),
            horizontalAlignment = Alignment.CenterHorizontally
        ) {
            Text(
                text = stringResource(R.string.app_name),
                fontSize = 18.sp,
                fontWeight = FontWeight.Bold,
                modifier = Modifier.fillMaxWidth()
            )
            Column(
                modifier = Modifier.weight(1f).fillMaxWidth(),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.Center
            ) {
                PowerButton(phase, onToggle)
                Text(
                    text = statusLabel(phase),
                    fontSize = 28.sp,
                    fontWeight = FontWeight.Bold,
                    textAlign = TextAlign.Center,
                    modifier = Modifier.padding(top = 24.dp)
                )
                if (phase == Phase.ACIK && since > 0) {
                    UptimeText(since)
                }
                if (phase == Phase.KAPALI) {
                    Muted(stringResource(R.string.hint_tap_connect), Modifier.padding(top = 6.dp))
                }
            }
            val showStrategy = phase == Phase.ACIK && strategy.isNotEmpty()
            if (showStrategy || detail.isNotEmpty()) {
                InfoCard(if (showStrategy) strategy else "", detail)
            }
        }
    }
}

@Composable
private fun PowerButton(phase: Phase, onToggle: () -> Unit) {
    val colors = MaterialTheme.colorScheme
    val busy = phase == Phase.ACILIYOR || phase == Phase.KAPANIYOR
    val accent by animateColorAsState(
        targetValue = when (phase) {
            Phase.ACIK -> colors.primary
            Phase.HATA -> colors.error
            Phase.ACILIYOR, Phase.KAPANIYOR -> colors.secondary
            else -> colors.onSurfaceVariant
        },
        label = "accent"
    )
    // Only while busy: a running animation redraws every frame.
    val spin = if (busy) spinAngle() else null
    val label = buttonLabel(phase)

    Box(
        modifier = Modifier
            .size(168.dp)
            .clip(CircleShape)
            .clickable(enabled = !busy, onClick = onToggle)
            .semantics { contentDescription = label },
        contentAlignment = Alignment.Center
    ) {
        Canvas(Modifier.fillMaxSize()) {
            val stroke = Stroke(width = 3.dp.toPx(), cap = StrokeCap.Round)
            val inset = stroke.width / 2
            val arcSize = size.copy(width = size.width - stroke.width, height = size.height - stroke.width)
            val ring = if (phase == Phase.ACIK || phase == Phase.HATA) accent else colors.outline
            drawCircle(ring, radius = size.minDimension / 2 - inset, style = stroke)
            if (spin != null) {
                drawArc(accent, spin.value - 90f, 94f, false, Offset(inset, inset), arcSize, style = stroke)
            }
        }
        Box(
            modifier = Modifier
                .size(138.dp)
                .background(colors.surface, CircleShape)
                .border(1.dp, colors.outline, CircleShape),
            contentAlignment = Alignment.Center
        ) {
            PowerIcon(accent)
        }
    }
}

@Composable
private fun spinAngle(): State<Float> = rememberInfiniteTransition(label = "spin").animateFloat(
    initialValue = 0f,
    targetValue = 360f,
    animationSpec = infiniteRepeatable(tween(900, easing = LinearEasing)),
    label = "angle"
)

@Composable
private fun PowerIcon(color: Color) {
    Canvas(Modifier.size(44.dp)) {
        val stroke = Stroke(width = 4.dp.toPx(), cap = StrokeCap.Round)
        drawArc(color, -55f, 290f, false, style = stroke)
        drawLine(color, Offset(center.x, -stroke.width), Offset(center.x, center.y), stroke.width, StrokeCap.Round)
    }
}

@Composable
private fun InfoCard(strategy: String, detail: String) {
    val colors = MaterialTheme.colorScheme
    val shape = RoundedCornerShape(12.dp)
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .background(colors.surface, shape)
            .border(1.dp, colors.outline, shape)
            .padding(horizontal = 16.dp, vertical = 6.dp)
    ) {
        if (strategy.isNotEmpty()) {
            Row(
                modifier = Modifier.fillMaxWidth().padding(vertical = 10.dp),
                horizontalArrangement = Arrangement.SpaceBetween
            ) {
                Text(stringResource(R.string.method_label), fontSize = 14.sp)
                Muted(strategy)
            }
        }
        if (strategy.isNotEmpty() && detail.isNotEmpty()) {
            HorizontalDivider(color = colors.outline)
        }
        if (detail.isNotEmpty()) {
            Muted(detail, Modifier.padding(vertical = 10.dp))
        }
    }
}

@Composable
private fun Muted(text: String, modifier: Modifier = Modifier) {
    Text(
        text = text,
        fontSize = 13.sp,
        color = MaterialTheme.colorScheme.onSurfaceVariant,
        modifier = modifier
    )
}

@Composable
private fun UptimeText(since: Long) {
    var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
    LaunchedEffect(since) {
        while (true) {
            now = System.currentTimeMillis()
            delay(1000)
        }
    }
    val secs = ((now - since) / 1000).coerceAtLeast(0)
    Muted("%02d:%02d:%02d".format(secs / 3600, (secs % 3600) / 60, secs % 60), Modifier.padding(top = 6.dp))
}

@Composable
private fun buttonLabel(phase: Phase): String = stringResource(
    when (phase) {
        Phase.ACIK -> R.string.btn_on
        Phase.ACILIYOR -> R.string.btn_opening
        Phase.KAPANIYOR -> R.string.btn_closing
        Phase.HATA -> R.string.btn_retry
        else -> R.string.btn_off
    }
)

@Composable
private fun statusLabel(phase: Phase): String = stringResource(
    when (phase) {
        Phase.ACIK -> R.string.status_on
        Phase.ACILIYOR -> R.string.status_opening
        Phase.KAPANIYOR -> R.string.status_closing
        Phase.HATA -> R.string.status_error
        else -> R.string.status_off
    }
)
