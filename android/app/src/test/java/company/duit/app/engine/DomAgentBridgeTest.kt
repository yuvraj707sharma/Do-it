package company.duit.app.engine

import company.duit.app.data.DomElementItem
import company.duit.app.data.DomSnapshot
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class DomAgentBridgeTest {

    @Test
    fun buildWebStepPayload_redactsPasswordAndOtpNeverLeaksSecret() {
        val fakeSecret = "DuitTest123!"
        val fakeOtp = "994411"

        val rawJson = JSONObject()
            .put("url", "https://classroom.google.com/u/0/h")
            .put("title", "Sign in - Google Accounts")
            .put("page_text", "Enter your password")
            .put(
                "elements",
                JSONArray()
                    .put(
                        JSONObject()
                            .put("id", 1)
                            .put("tag", "input")
                            .put("type", "password")
                            .put("role", "")
                            .put("label", "Password")
                            .put("value", fakeSecret)
                    )
                    .put(
                        JSONObject()
                            .put("id", 2)
                            .put("tag", "input")
                            .put("type", "text")
                            .put("role", "")
                            .put("label", "Enter 6-digit OTP")
                            .put("value", fakeOtp)
                    )
                    .put(
                        JSONObject()
                            .put("id", 3)
                            .put("tag", "input")
                            .put("type", "email")
                            .put("role", "")
                            .put("label", "Email or phone")
                            .put("value", "student@example.com")
                    )
            )
            .put("hazards", JSONArray().put("login_password").put("otp"))

        val parsed = DomAgentBridge.parseSnapshotJson(rawJson)
        val wirePayload = DomAgentBridge.buildWebStepPayload(
            goal = "Submit assignment",
            step = 1,
            snapshot = parsed,
            history = emptyList()
        )
        val wireStr = wirePayload.toString()

        assertFalse("fake password must NEVER appear in outbound JSON", wireStr.contains(fakeSecret))
        assertFalse("fake OTP must NEVER appear in outbound JSON", wireStr.contains(fakeOtp))
        assertTrue(wireStr.contains("student@example.com"))

        val elements = wirePayload.getJSONArray("elements")
        assertEquals("[REDACTED]", elements.getJSONObject(0).getString("value"))
        assertEquals("[REDACTED]", elements.getJSONObject(1).getString("value"))
        assertEquals("student@example.com", elements.getJSONObject(2).getString("value"))

        // Also assert sanitizeSnapshot scrubs even when label accidentally echoed a password value.
        val directSnap = DomSnapshot(
            url = "https://accounts.google.com",
            title = "Login",
            pageText = "Login",
            elements = listOf(
                DomElementItem(
                    id = 1,
                    tag = "input",
                    type = "password",
                    role = "",
                    label = fakeSecret,
                    value = fakeSecret,
                    x = 0,
                    y = 0,
                    w = 100,
                    h = 40,
                    disabled = false,
                    checked = false
                )
            ),
            hazards = listOf("login_password")
        )
        val directWire = DomAgentBridge.buildWebStepPayload(
            goal = "Log in",
            step = 1,
            snapshot = directSnap,
            history = emptyList()
        ).toString()
        assertFalse("password in label fallback must NEVER appear in outbound JSON", directWire.contains(fakeSecret))
    }
}
