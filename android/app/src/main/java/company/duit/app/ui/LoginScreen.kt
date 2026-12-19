package company.duit.app.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.KeyboardArrowDown
import androidx.compose.material.icons.filled.KeyboardArrowUp
import androidx.compose.material.icons.filled.Visibility
import androidx.compose.material.icons.filled.VisibilityOff
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import company.duit.app.ui.theme.DuitDanger
import company.duit.app.ui.theme.DuitEmerald
import company.duit.app.ui.theme.DuitHairline
import company.duit.app.ui.theme.DuitHairlineStrong
import company.duit.app.ui.theme.DuitMidnight
import company.duit.app.ui.theme.DuitSurface
import company.duit.app.ui.theme.DuitSurfaceElevated
import company.duit.app.ui.theme.DuitTextMuted
import company.duit.app.ui.theme.DuitTextPrimary

@Composable
fun LoginScreen(
    initialBaseUrl: String,
    loading: Boolean,
    errorMessage: String?,
    onLogin: (baseUrl: String, phone: String, secret: String) -> Unit
) {
    var baseUrl by remember { mutableStateOf(initialBaseUrl) }
    var phone by remember { mutableStateOf("") }
    var secret by remember { mutableStateOf("") }
    var showCode by remember { mutableStateOf(true) }
    var showAdvanced by remember { mutableStateOf(false) }
    val haptics = LocalHapticFeedback.current

    val fieldColors = OutlinedTextFieldDefaults.colors(
        focusedContainerColor = DuitSurfaceElevated,
        unfocusedContainerColor = DuitSurfaceElevated,
        focusedBorderColor = DuitEmerald.copy(alpha = 0.7f),
        unfocusedBorderColor = DuitHairline,
        focusedTextColor = DuitTextPrimary,
        unfocusedTextColor = DuitTextPrimary,
        cursorColor = DuitEmerald,
        focusedLabelColor = DuitEmerald,
        unfocusedLabelColor = DuitTextMuted
    )

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(DuitMidnight)
            .statusBarsPadding()
            .navigationBarsPadding()
            .imePadding()
    ) {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 24.dp, vertical = 28.dp),
            verticalArrangement = Arrangement.Center,
            horizontalAlignment = Alignment.CenterHorizontally
        ) {
            DuitMascotAvatar(size = 86.dp, breathing = true)
            Spacer(modifier = Modifier.height(16.dp))
            DuitWordmark(height = 28.dp)
            Spacer(modifier = Modifier.height(8.dp))
            Text(
                text = "Personal AI Chief of Staff",
                style = MaterialTheme.typography.bodyMedium,
                color = DuitTextMuted
            )

            Spacer(modifier = Modifier.height(28.dp))

            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(RoundedCornerShape(24.dp))
                    .background(DuitSurface)
                    .border(0.75.dp, DuitHairlineStrong, RoundedCornerShape(24.dp))
                    .padding(20.dp)
            ) {
                Text(
                    text = "Pair your device",
                    style = MaterialTheme.typography.titleMedium,
                    color = DuitTextPrimary
                )
                Spacer(modifier = Modifier.height(4.dp))
                Text(
                    text = "Send /app-code to DUIT on WhatsApp and paste the 8-character code below.",
                    style = MaterialTheme.typography.bodySmall,
                    color = DuitTextMuted
                )
                Spacer(modifier = Modifier.height(16.dp))

                OutlinedTextField(
                    value = secret,
                    onValueChange = { secret = it },
                    label = { Text("Pairing Code (e.g. ABCD-EFGH)") },
                    singleLine = true,
                    shape = RoundedCornerShape(16.dp),
                    colors = fieldColors,
                    keyboardOptions = KeyboardOptions(capitalization = KeyboardCapitalization.Characters),
                    visualTransformation = if (showCode) VisualTransformation.None else PasswordVisualTransformation(),
                    trailingIcon = {
                        IconButton(onClick = { showCode = !showCode }) {
                            Icon(
                                imageVector = if (showCode) Icons.Filled.VisibilityOff else Icons.Filled.Visibility,
                                contentDescription = "Toggle code visibility",
                                tint = DuitTextMuted
                            )
                        }
                    },
                    modifier = Modifier.fillMaxWidth()
                )

                Spacer(modifier = Modifier.height(10.dp))

                OutlinedTextField(
                    value = phone,
                    onValueChange = { phone = it },
                    label = { Text("WhatsApp Phone Number") },
                    singleLine = true,
                    shape = RoundedCornerShape(16.dp),
                    colors = fieldColors,
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Phone),
                    modifier = Modifier.fillMaxWidth()
                )

                if (!errorMessage.isNullOrBlank()) {
                    Spacer(modifier = Modifier.height(12.dp))
                    Text(
                        text = errorMessage,
                        color = DuitDanger,
                        style = MaterialTheme.typography.bodySmall
                    )
                }

                Spacer(modifier = Modifier.height(18.dp))

                Button(
                    onClick = {
                        haptics.performHapticFeedback(HapticFeedbackType.TextHandleMove)
                        onLogin(baseUrl, phone, secret)
                    },
                    enabled = !loading && baseUrl.isNotBlank() && secret.isNotBlank(),
                    shape = RoundedCornerShape(26.dp),
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(52.dp),
                    colors = ButtonDefaults.buttonColors(
                        containerColor = DuitEmerald,
                        contentColor = Color(0xFF031F0E),
                        disabledContainerColor = DuitSurfaceElevated,
                        disabledContentColor = DuitTextMuted
                    )
                ) {
                    if (loading) {
                        CircularProgressIndicator(
                            modifier = Modifier.size(20.dp),
                            strokeWidth = 2.dp,
                            color = Color(0xFF031F0E)
                        )
                    } else {
                        Text(
                            text = "Continue",
                            style = MaterialTheme.typography.labelLarge,
                            fontWeight = FontWeight.SemiBold
                        )
                    }
                }
            }

            Spacer(modifier = Modifier.height(14.dp))
            Column(horizontalAlignment = Alignment.CenterHorizontally) {
                Row(
                    modifier = Modifier
                        .clip(RoundedCornerShape(12.dp))
                        .clickable { showAdvanced = !showAdvanced }
                        .padding(horizontal = 10.dp, vertical = 6.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.Center
                ) {
                    Text(
                        text = if (showAdvanced) "Hide custom server" else "Private end-to-end session • Custom server",
                        style = MaterialTheme.typography.labelSmall,
                        color = DuitTextMuted
                    )
                    Spacer(modifier = Modifier.width(4.dp))
                    Icon(
                        imageVector = if (showAdvanced) Icons.Filled.KeyboardArrowUp else Icons.Filled.KeyboardArrowDown,
                        contentDescription = null,
                        tint = DuitTextMuted,
                        modifier = Modifier.size(16.dp)
                    )
                }
                AnimatedVisibility(visible = showAdvanced) {
                    Column(modifier = Modifier.padding(top = 8.dp)) {
                        OutlinedTextField(
                            value = baseUrl,
                            onValueChange = { baseUrl = it },
                            label = { Text("Server Endpoint") },
                            singleLine = true,
                            shape = RoundedCornerShape(16.dp),
                            colors = fieldColors,
                            modifier = Modifier.fillMaxWidth()
                        )
                    }
                }
            }
        }
    }
}
