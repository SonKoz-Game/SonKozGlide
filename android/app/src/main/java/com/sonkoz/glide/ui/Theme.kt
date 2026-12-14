package com.sonkoz.glide.ui

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

// Same palette as the Windows app; the design is dark only.
private val Colors = darkColorScheme(
    primary = Color(0xFF4EDEA3),
    secondary = Color(0xFFF6B73C),
    error = Color(0xFFEF6262),
    background = Color(0xFF0A0F1A),
    surface = Color(0xFF171C29),
    outline = Color(0xFF2A3142),
    onBackground = Color(0xFFF2F6FB),
    onSurface = Color(0xFFF2F6FB),
    onSurfaceVariant = Color(0xFF93A0AE)
)

@Composable
fun GlideTheme(content: @Composable () -> Unit) {
    MaterialTheme(colorScheme = Colors, content = content)
}
