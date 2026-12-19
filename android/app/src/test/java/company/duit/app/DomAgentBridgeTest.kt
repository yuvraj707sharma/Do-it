package company.duit.app

import company.duit.app.data.WebAgentDecision
import company.duit.app.engine.DomAgentBridge
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class DomAgentBridgeTest {

    @Test
    fun parseSnapshotJson_parsesElementsAndHazards() {
        val raw = JSONObject()
            .put("url", "https://example.com/search")
            .put("title", "Search Portal")
            .put("page_text", "Welcome to portal")
            .put(
                "elements",
                JSONArray().put(
                    JSONObject()
                        .put("id", 1)
                        .put("tag", "input")
                        .put("type", "text")
                        .put("label", "Query")
                        .put("value", "")
                        .put("x", 10)
                        .put("y", 20)
                        .put("w", 200)
                        .put("h", 40)
                )
            )
            .put("hazards", JSONArray().put("captcha"))

        val snap = DomAgentBridge.parseSnapshotJson(raw)
        assertEquals("https://example.com/search", snap.url)
        assertEquals(1, snap.elements.size)
        assertEquals("Query", snap.elements[0].label)
        assertEquals(listOf("captcha"), snap.hazards)
    }

    @Test
    fun buildExecuteActionJs_handlesTypeAndScroll() {
        val typeDec = WebAgentDecision(
            action = "type",
            elementId = 3,
            text = "Software Intern",
            submit = true,
            direction = "",
            url = "",
            thought = "",
            reason = "",
            summary = "",
            mode = "js_dom"
        )
        val typeJs = DomAgentBridge.buildExecuteActionJs(typeDec)
        assertTrue(typeJs.contains("data-duit-id=\"3\""))
        assertTrue(typeJs.contains("Software Intern"))
        assertTrue(typeJs.contains("requestSubmit"))

        val scrollDec = WebAgentDecision(
            action = "scroll",
            elementId = 0,
            text = "",
            submit = false,
            direction = "down",
            url = "",
            thought = "",
            reason = "",
            summary = "",
            mode = "js_dom"
        )
        val scrollJs = DomAgentBridge.buildExecuteActionJs(scrollDec)
        assertTrue(scrollJs.contains("window.scrollBy"))
    }
}
