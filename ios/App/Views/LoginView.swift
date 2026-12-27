import SwiftUI

struct LoginView: View {
    var forConnectors = false
    @Environment(Account.self) private var account
    @State private var provider: LoginProvider?
    @State private var github = false

    var body: some View {
        ScrollView {
            VStack(spacing: 12) {
                Image("Brand").resizable().frame(width: 58, height: 58).accessibilityHidden(true)
                Text("登录 Personal Agent").font(.title2.bold()).padding(.top, 6)
                Text(forConnectors ? "登录后，再单独选择要连接的 Google 账号和权限。" : "登录后即可发送消息，在不同设备上继续对话。")
                    .font(.subheadline).foregroundStyle(.secondary)
                VStack(spacing: 12) {
                    signInButton(.apple, title: "通过 Apple 登录", id: "appleLogin")
                    signInButton(.google, title: "使用 Google 登录", id: "googleLogin")
                    Button { github = true } label: {
                        HStack(spacing: 9) {
                            Image("GitHub").resizable().frame(width: 18, height: 18)
                            Text("使用 GitHub 登录").font(.subheadline.weight(.medium))
                        }
                        .frame(maxWidth: .infinity, minHeight: 44).contentShape(Rectangle())
                    }.buttonStyle(.plain).accessibilityIdentifier("signIn")
                }
                .disabled(account.api == nil || account.busy || provider != nil)
                .padding(.top, 14)
                if account.busy { ProgressView("正在验证登录…").font(.subheadline) }
                if account.api == nil {
                    Text("云端服务未配置").font(.footnote).foregroundStyle(.secondary)
                } else if let problem = account.problem {
                    Text(problem).font(.footnote).foregroundStyle(.secondary)
                    if !account.busy { Button("重新验证已有登录") { Task { await account.verify() } }.font(.footnote) }
                }
                Text("不同登录方式对应独立账号。查看原来的对话，请使用 GitHub 登录。")
                    .font(.footnote).foregroundStyle(.secondary).padding(.top, 4)
            }
            .multilineTextAlignment(.center).frame(maxWidth: 390)
            .padding(.horizontal, 30).padding(.top, forConnectors ? 70 : 20).padding(.bottom, 20)
            .frame(maxWidth: .infinity)
        }
        .scrollBounceBehavior(.basedOnSize)
        .navigationBarTitleDisplayMode(.inline)
        .task(id: provider) {
            guard let provider else { return }
            await account.signIn(provider)
            self.provider = nil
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

    private func signInButton(_ option: LoginProvider, title: String, id: String) -> some View {
        Button { provider = option } label: {
            HStack(spacing: 9) {
                if option == .apple {
                    Image(systemName: "apple.logo").font(.system(size: 21))
                } else {
                    Image("Google").resizable().frame(width: 21, height: 21)
                }
                Text(title).font(.body.weight(.medium))
            }
            .foregroundStyle(option == .apple ? Color.white : Color.black)
            .frame(maxWidth: .infinity, minHeight: 52)
            .background(option == .apple ? Color.black : Color.white, in: Capsule())
            .overlay(Capsule().stroke(Color.gray.opacity(0.55), lineWidth: 1))
            .contentShape(Capsule())
        }
        .buttonStyle(.plain).accessibilityIdentifier(id)
    }
}
