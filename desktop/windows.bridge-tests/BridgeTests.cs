using System.Text;
using Microsoft.Web.WebView2.Core;

namespace Cage.Windows;

// Compiled only by -p:CageBridgeTests=true. Exercise MainWindow's real
// WebView2 message handler without starting a gateway or using a user profile.
internal sealed partial class MainWindow
{
    private static int exitCode = 1;

    [STAThread]
    private static int Main()
    {
        var root = Directory.CreateTempSubdirectory("cage-bridge-");
        Environment.SetEnvironmentVariable("CLAUDE_CAGE_CONFIG", Path.Combine(root.FullName, "config.json"));
        Environment.SetEnvironmentVariable("WEBVIEW2_USER_DATA_FOLDER", null);
        Environment.SetEnvironmentVariable("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--use-fake-device-for-media-stream");
        ApplicationConfiguration.Initialize();
        using var window = new MainWindow { ShowInTaskbar = false, Opacity = 0 };
        window.tray.Visible = false;
        using var watchdog = new System.Windows.Forms.Timer { Interval = 45000 };
        watchdog.Tick += (_, _) => {
            Console.Error.WriteLine("Bridge test timeout: " + window.smokePhase);
            window.allowQuit = true;
            window.Close();
        };
        watchdog.Start();
        Application.Run(window);
        return exitCode;
    }

    private static void Require(bool ok, string step)
    {
        if (!ok) throw new InvalidOperationException(step);
    }

    private async Task RunBridgeTests(CoreWebView2 core)
    {
        try
        {
            expectedPort = 17888;
            core.AddWebResourceRequestedFilter("*", CoreWebView2WebResourceContext.All);
            core.WebResourceRequested += (_, e) => {
                var bytes = Encoding.UTF8.GetBytes("<!doctype html><title>Bridge test</title>");
                e.Response = core.Environment.CreateWebResourceResponse(new MemoryStream(bytes), 200, "OK", "Content-Type: text/html");
            };
            async Task Navigate(string view)
            {
                var loaded = new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);
                void Done(object? sender, CoreWebView2NavigationCompletedEventArgs args) => loaded.TrySetResult(args.IsSuccess);
                core.NavigationCompleted += Done;
                try
                {
                    core.Navigate($"http://localhost:{expectedPort}/{view}");
                    Require(await loaded.Task.WaitAsync(TimeSpan.FromSeconds(8)), "navigation " + view);
                }
                finally { core.NavigationCompleted -= Done; }
            }
            async Task Run(string step, string body)
            {
                smokePhase = step;
                await core.ExecuteScriptAsync("""
                    window.outcome = null;
                    (async () => {
                      const send = (action, connection_id, props = {}) =>
                        window.webkit.messageHandlers.cage.postMessage({action, connection_id, ...props});
                      const denied = async promise => {
                        try { await promise; } catch (e) {
                          if (e.message.includes("工作环境已切换")) return;
                          throw e;
                        }
                        throw Error("unexpected acceptance");
                      };
                      const check = ok => { if (!ok) throw Error("unexpected result"); };
                    """ + body + """
                    })().then(() => window.outcome = "ok", e => window.outcome = String(e));
                    """);
                for (var i = 0; i < 200; i++)
                {
                    var result = await core.ExecuteScriptAsync("window.outcome");
                    if (result != "null")
                    {
                        Require(result == "\"ok\"", step + " " + result);
                        Console.WriteLine("PASS " + step);
                        return;
                    }
                    await Task.Delay(25);
                }
                throw new TimeoutException(step);
            }

            await Navigate("A");
            var popup = new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);
            core.NewWindowRequested += (_, e) => popup.TrySetResult(e.Handled);
            await core.ExecuteScriptAsync("void window.open('/synthetic-consent','_blank')");
            Require(await popup.Task.WaitAsync(TimeSpan.FromSeconds(5)), "unhandled popup");
            Console.WriteLine("PASS synthetic consent popup contained");
            await Run("managed input and file routes", """
                await send("bindView", "A", {managed:true});
                const revision = await send("clipboardRevision", "A");
                check((await send("clipboardWrite", "A", {revision: (revision - 1) >>> 0, text:"stale"})).superseded);
                for (const action of ["uploadHostFiles","desktopFileAction","saveBrowserDownload",
                       "browserDownloadAction","clipboardSyncRead","clipboardSyncWrite","clipboardReadContent"])
                  await denied(send(action,"A"));
                window.inputOwner = crypto.randomUUID();
                check(await send("remoteInput","A",{operation:"activate", owner:inputOwner, x:1,y:1,height:18}));
                """);
            Require(!desktopView.AllowsMicrophone, "managed microphone");
            await Run("microphone rejected", """
                try {
                  const stream = await navigator.mediaDevices.getUserMedia({audio:true});
                  stream.getTracks().forEach(t => t.stop());
                  throw Error("unexpected microphone access");
                } catch (e) { check(e.name === "NotAllowedError"); }
                """);
            var sample = Path.Combine(Backend.Root, "synthetic.txt");
            File.WriteAllText(sample, "fixture");
            var old = documentGeneration;
            RememberFiles([sample], "A", old);
            pendingNotification = ("1111111111111111", "A");
            await Run("pending replies canceled and suspension enforced", """
                const pending = denied(send("clipboardRevision","A"));
                await send("suspendView","A");
                await pending;
                await denied(send("showNotification","A"));
                await denied(send("resumeView","B"));
                """);
            Require(fileSelections.Count == 0 && pendingNotification == null && !nativeInput.Visible, "release view");
            await Run("rollback and second suspension", """
                await send("resumeView","A");
                check(!await send("remoteInput","A",{operation:"cancel",owner:inputOwner}));
                await send("suspendView","A");
                """);
            await Navigate("B");
            await Run("new document rejects stale A", """
                await send("bindView","B",{managed:true});
                for (const action of ["remoteInput","showNotification","clipboardWrite","uploadHostFiles",
                        "browserDownloadAction","chooseProjectFolder"])
                  await denied(send(action,"A"));
                await denied(send("bindView","A",{managed:true}));
                """);
            Require(new Uri(core.Source).AbsolutePath == "/B", "popup navigated the new view");
            for (int i = 0; i < 16; i++) RememberFiles([sample], "B", documentGeneration);
            var before = fileSelections.Keys.ToHashSet();
            try
            {
                RememberFiles([sample], "A", old);
                throw new InvalidOperationException("accepted expired picker");
            }
            catch (InvalidDataException) { }
            Require(before.SetEquals(fileSelections.Keys), "expired picker evicted a current selection");
            await Navigate("A2");
            Require(fileSelections.Count == 0, "file references leaked on navigation");
            await Run("A reentry rejects stale A and B", """
                await send("bindView","A2",{managed:true});
                await denied(send("remoteInput","A"));
                await denied(send("clipboardRevision","B"));
                await send("clipboardRevision","A2");
                """);
            Console.WriteLine("PASS file references, notification target and IME release");
            exitCode = 0;
        }
        catch (Exception ex) { Console.Error.WriteLine(ex); }
        finally { allowQuit = true; Close(); }
    }
}
