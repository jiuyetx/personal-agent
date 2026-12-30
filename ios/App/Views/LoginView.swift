import SwiftUI

struct LoginView: View {
    var forConnectors = false
    @Environment(Account.self) private var account
    @State private var signingInWithGoogle = false
    @State private var github = false
    @State private var showLoginError = false

    var body: some View {
        ScrollView {
            VStack(spacing: 12) {
                Image("IlluWelcome")
                    .resizable().scaledToFit().frame(maxWidth: 190)
                    .padding(.top, forConnectors ? 10 : 0)
                    .accessibilityHidden(true)
                Text("登录 Personal Agent").font(.title2.bold()).padding(.top, 6)
                Text(forConnectors ? "登录后，再单独选择要连接的 Google 账号和权限。" : "登录后即可发送消息，在不同设备上继续对话。")
                    .font(.subheadline).foregroundStyle(.secondary)
                VStack(spacing: 12) {
                    loginButton("Google", loading: signingInWithGoogle) {
                        signingInWithGoogle = true
                    }.accessibilityIdentifier("googleLogin")
                    loginButton("GitHub") {
                        if account.api == nil {
                            account.problem = AgentError.noService.localizedDescription
                            showLoginError = true
                        } else {
                            github = true
                        }
                    }.accessibilityIdentifier("signIn")
                }
                .disabled(account.busy || signingInWithGoogle)
                .padding(.top, 14)
                if account.busy && !signingInWithGoogle { ProgressView("正在验证登录…").font(.subheadline) }
                if account.api == nil {
                    Text("云端服务未配置").font(.footnote).foregroundStyle(.secondary)
                } else if let problem = account.problem, !showLoginError {
                    Text(problem).font(.footnote).foregroundStyle(.secondary)
                    if !account.busy { Button("重新验证已有登录") { Task { await account.verify() } }.font(.footnote) }
                }
                Text("Google 和 GitHub 账号相互独立。查看历史对话，请使用原来的登录方式。")
                    .font(.footnote).foregroundStyle(.secondary).padding(.top, 4)
            }
            .multilineTextAlignment(.center).frame(maxWidth: 390)
            .padding(.horizontal, 30).padding(.top, forConnectors ? 24 : 8).padding(.bottom, 20)
            .frame(maxWidth: .infinity)
        }
        .scrollBounceBehavior(.basedOnSize)
        .navigationBarTitleDisplayMode(.inline)
        .task(id: signingInWithGoogle) {
            guard signingInWithGoogle else { return }
            await account.signIn(.google)
            if !Task.isCancelled && account.problem != nil { showLoginError = true }
            signingInWithGoogle = false
        }
        .alert("无法登录", isPresented: $showLoginError, presenting: account.problem) { _ in
            if account.api != nil {
                Button("使用 GitHub 登录") {
                    account.problem = nil
                    github = true
                }
            }
            Button(account.api == nil ? "好" : "取消", role: .cancel) { account.problem = nil }
        } message: { problem in
            Text(problem)
        }
        .sheet(isPresented: $github) {
            if let api = account.api {
                NavigationStack {
                    GitHubLogin(endpoint: api.endpoint) { result in
                        github = false
                        switch result {
                        case .success(let cookie): Task { await account.verify(cookie: cookie) }
                        case .failure(let error): account.problem = error.localizedDescription
                        }
                    }
                    .navigationTitle("GitHub 登录")
                    .navigationBarTitleDisplayMode(.inline)
                    .toolbar {
                        ToolbarItem(placement: .cancellationAction) { Button("取消") { github = false } }
                    }
                }
            }
        }
    }

    private func loginButton(_ name: String, loading: Bool = false, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: 9) {
                if loading {
                    ProgressView().tint(.primary)
                } else {
                    Image(name).resizable().frame(width: 21, height: 21)
                }
                Text(loading ? "正在通过 \(name) 登录…" : "使用 \(name) 登录")
                    .font(.body.weight(.medium))
            }
            .foregroundStyle(.primary)
            .frame(maxWidth: .infinity, minHeight: 52)
            .background(.background, in: .rect(cornerRadius: 14, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: 14, style: .continuous).stroke(Color.hairline, lineWidth: 0.5))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }
}
