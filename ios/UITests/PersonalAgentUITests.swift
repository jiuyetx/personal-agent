import XCTest

@MainActor
final class PersonalAgentUITests: XCTestCase {
    private func launch() -> XCUIApplication {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launchArguments = ["-SkipSessionRestore", "-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"]
        app.launch()
        return app
    }

    private func capture(_ app: XCUIApplication, named name: String) {
        let photo = XCTAttachment(screenshot: app.screenshot())
        photo.name = name
        photo.lifetime = .keepAlways
        add(photo)
    }

    func testChatFirstAndSignInOptions() {
        let app = launch()
        XCTAssertTrue(app.buttons["login"].waitForExistence(timeout: 10))
        XCTAssertTrue(app.textFields["messageInput"].exists || app.textViews["messageInput"].exists)
        XCTAssertFalse(app.buttons["sendMessage"].isEnabled)
        XCTAssertFalse(app.buttons["deviceChat"].exists)
        XCTAssertFalse(app.buttons["newNote"].exists)
        XCTAssertFalse(app.buttons["cloudChat"].exists)
        capture(app, named: "Chat-Home")
        app.buttons["login"].tap()
        XCTAssertTrue(app.buttons["appleLogin"].waitForExistence(timeout: 5))
        XCTAssertTrue(app.buttons["googleLogin"].exists)
        XCTAssertTrue(app.buttons["signIn"].exists)
        capture(app, named: "Account-Options")
        #if CHECK_LOGIN_PAGE
        app.buttons["signIn"].tap()
        XCTAssertTrue(app.webViews.firstMatch.waitForExistence(timeout: 10))
        XCTAssertTrue(app.webViews.textFields.firstMatch.waitForExistence(timeout: 25))
        #endif
    }

    func testUnsignedDraftSurvivesLoginDismissal() {
        let app = launch()
        let prompt = "帮我安排今天的工作"
        XCTAssertTrue(app.buttons[prompt].waitForExistence(timeout: 10))
        app.buttons[prompt].tap()
        let field = app.descendants(matching: .any).matching(identifier: "messageInput").firstMatch
        field.typeText(" 9")
        let send = app.buttons["sendMessage"]
        XCTAssertTrue(send.isEnabled)
        send.tap()
        let close = app.buttons["closeLogin"]
        XCTAssertTrue(close.waitForExistence(timeout: 5))
        close.tap()
        XCTAssertTrue(send.waitForExistence(timeout: 5))
        XCTAssertEqual(field.value as? String, prompt + " 9")
        XCTAssertTrue(send.isEnabled)
        XCTAssertFalse(app.buttons["停止"].exists)
    }

    func testHistoryPromptsForSignIn() {
        let app = launch()
        let menu = app.buttons["chatMenu"]
        XCTAssertTrue(menu.waitForExistence(timeout: 10))
        menu.tap()
        let history = app.buttons["历史记录"]
        XCTAssertTrue(history.waitForExistence(timeout: 5))
        history.tap()
        XCTAssertTrue(app.buttons["googleLogin"].waitForExistence(timeout: 5))
        app.buttons["closeLogin"].tap()
        XCTAssertTrue(app.buttons["login"].waitForExistence(timeout: 5))
        XCTAssertFalse(app.navigationBars["云端历史"].exists)
    }
}

extension PersonalAgentUITests {
    private func catalog() -> XCUIApplication {
        let app = launch()
        let button = app.buttons["connectors"]
        XCTAssertTrue(button.waitForExistence(timeout: 10))
        button.tap()
        XCTAssertTrue(app.navigationBars["连接器"].waitForExistence(timeout: 5))
        return app
    }

    func testConnectorCatalogAndSearch() {
        let app = catalog()
        for kind in ["calendar", "gmail", "events", "health", "reminders"] {
            XCTAssertTrue(app.buttons["connector-" + kind].waitForExistence(timeout: 3))
        }
        capture(app, named: "Connector-Center")
        let field = app.textFields["connectorSearch"]
        field.tap()
        field.typeText("Gmail")
        XCTAssertTrue(app.buttons["connector-gmail"].exists)
        XCTAssertFalse(app.buttons["connector-events"].exists)
        app.buttons["connector-gmail"].tap()
        XCTAssertTrue(app.buttons["googleLogin"].waitForExistence(timeout: 5))
        XCTAssertTrue(app.buttons["appleLogin"].exists)
    }

    func testHealthStartsWithConsent() {
        let app = catalog()
        app.buttons["connector-health"].tap()
        XCTAssertTrue(app.navigationBars["健康"].waitForExistence(timeout: 5))
        XCTAssertTrue(app.buttons["requestDeviceAccess"].exists || app.staticTexts["此设备不支持健康数据。"].exists)
        XCTAssertFalse(app.buttons["signIn"].exists)
    }

    #if CONNECTOR_SIMULATOR_QA && targetEnvironment(simulator)
    // Only run on a disposable simulator with calendar and reminders preauthorized.
    func testDeviceConnectorRoundTrip() {
        for kind in ["events", "reminders"] {
            let app = catalog()
            app.buttons["connector-" + kind].tap()
            let request = app.buttons["requestDeviceAccess"]
            XCTAssertTrue(request.waitForExistence(timeout: 5))
            request.tap()
            let create = app.buttons[kind == "events" ? "新建日程" : "新建提醒"]
            XCTAssertTrue(create.waitForExistence(timeout: 6))
            create.tap()
            let field = app.textFields["标题"]
            XCTAssertTrue(field.waitForExistence(timeout: 5))
            field.tap()
            let name = "Connector " + kind + " " + UUID().uuidString.prefix(5)
            field.typeText(name)
            app.buttons["保存"].tap()
            XCTAssertTrue(app.staticTexts[name].waitForExistence(timeout: 7))
            app.navigationBars.buttons.firstMatch.tap()
            let linked = app.segmentedControls.buttons["已连接"]
            XCTAssertTrue(linked.waitForExistence(timeout: 5))
            linked.tap()
            app.buttons["connector-" + kind].tap()
            XCTAssertTrue(app.staticTexts[name].waitForExistence(timeout: 7))
            if kind == "reminders" {
                app.buttons["完成提醒"].firstMatch.tap()
                app.sheets.buttons["标记为完成"].tap()
                XCTAssertTrue(app.staticTexts[name].waitForNonExistence(timeout: 6))
            }
            app.buttons["断开连接"].tap()
            app.sheets.buttons["断开连接"].tap()
            XCTAssertTrue(request.waitForExistence(timeout: 5))
        }
    }
    #endif
}
