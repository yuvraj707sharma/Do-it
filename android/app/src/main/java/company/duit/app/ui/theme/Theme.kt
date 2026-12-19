package company.duit.app.ui.theme

import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.sp

// Pure OLED Pitch Black surfaces paired with official DUIT emerald (#1ECA60) & warm orange user accents
val DuitMidnight = Color(0xFF000000)
val DuitSurface = Color(0xFF0A0A0C)
val DuitSurfaceElevated = Color(0xFF111114)
val DuitCard = Color(0xFF17171C)
val DuitUserBubble = Color(0xFF281607)
val DuitUserBorder = Color(0x52FB923C)
val DuitHairline = Color(0x18FFFFFF)
val DuitHairlineStrong = Color(0x2AFFFFFF)

val DuitEmerald = Color(0xFF1ECA60)
val DuitEmeraldSoft = Color(0x1F1ECA60)
val DuitOrange = Color(0xFFFF9500)
val DuitOrangeBright = Color(0xFFFFB340)
val DuitOrangeSoft = Color(0x24FF9500)
val DuitSky = Color(0xFF60A5FA)
val DuitTextPrimary = Color(0xFFF5F7FA)
val DuitTextSecondary = Color(0xFFCBD5E1)
val DuitTextMuted = Color(0xFF8B93A4)
val DuitAmber = Color(0xFFF59E0B)
val DuitDanger = Color(0xFFFF453A) // Apple system red (dark)

private val DuitColorScheme = darkColorScheme(
    primary = DuitEmerald,
    onPrimary = Color(0xFF031F0E),
    secondary = DuitSky,
    background = DuitMidnight,
    onBackground = DuitTextPrimary,
    surface = DuitSurface,
    onSurface = DuitTextPrimary,
    surfaceVariant = DuitCard,
    onSurfaceVariant = DuitTextMuted,
    outline = DuitHairlineStrong,
    error = DuitDanger
)

private val DuitTypography = Typography(
    headlineMedium = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.SemiBold,
        fontSize = 26.sp,
        lineHeight = 32.sp,
        letterSpacing = (-0.5).sp
    ),
    titleMedium = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.SemiBold,
        fontSize = 18.sp,
        lineHeight = 24.sp,
        letterSpacing = (-0.3).sp
    ),
    titleSmall = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Medium,
        fontSize = 15.sp,
        lineHeight = 20.sp,
        letterSpacing = (-0.2).sp
    ),
    bodyLarge = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Normal,
        fontSize = 15.5.sp,
        lineHeight = 23.sp,
        letterSpacing = (-0.1).sp
    ),
    bodyMedium = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Normal,
        fontSize = 15.sp,
        lineHeight = 22.5.sp,
        letterSpacing = (-0.05).sp
    ),
    bodySmall = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Normal,
        fontSize = 13.sp,
        lineHeight = 18.sp
    ),
    labelLarge = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Medium,
        fontSize = 14.sp,
        lineHeight = 18.sp,
        letterSpacing = (-0.1).sp
    ),
    labelSmall = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Medium,
        fontSize = 11.5.sp,
        lineHeight = 15.sp,
        letterSpacing = 0.1.sp
    )
)

@Composable
fun DuitTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = DuitColorScheme,
        typography = DuitTypography,
        content = content
    )
}
