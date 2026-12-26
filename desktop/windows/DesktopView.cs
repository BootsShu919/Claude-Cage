namespace Cage.Windows;

// A WebView document can bind to just one gateway generation. Native commands
// carrying user data are suspended before commit, including a failed commit
// until its original view explicitly resumes.
internal sealed class DesktopView
{
    private string connection = "";
    private bool managed;
    public bool Suspended { get; private set; }
    public bool AllowsMicrophone => !managed && !Suspended;

    public void Reset()
    {
        connection = "";
        managed = Suspended = false;
    }

    public void Bind(string id, bool project)
    {
        if (id.Length == 0 || Suspended || connection.Length != 0 && (id != connection || managed != project))
            throw new InvalidOperationException("工作环境已切换，请在当前环境重新操作。");
        connection = id;
        managed = project;
    }

    public void Suspend(string id, bool suspend)
    {
        if (id.Length == 0 || id != connection || Suspended == suspend)
            throw new InvalidOperationException("工作环境已切换，请在当前环境重新操作。");
        Suspended = suspend;
    }

    public bool Allows(string action, string id, string purpose)
    {
        if (action is "refreshSession" or "reconnect" or "quitNow") return true;
        if (Suspended) return action == "resumeView" && id == connection;
        // Legacy and client-only windows have no project pool.
        if (connection.Length == 0) return action != "chooseProjectFolder";
        if (action is "remoteInput" or "showNotification" or "chooseProjectFolder" or "chooseFolder" or
            "clipboardRead" or "clipboardWrite" or "clipboardReadContent" or "clipboardRevision" or
            "clipboardSyncRead" or "clipboardSyncWrite" or "clipboardSyncRelease" or "clipboardSyncCancel" or
            "shareLocalProject" or "chooseUploadFiles" or "uploadHostFiles" or "saveBrowserDownload" or
            "browserDownloadAction" or "desktopFileAction")
        {
            if (id != connection) return false;
            if (managed) return action is "remoteInput" or "showNotification" or "chooseProjectFolder" or
                "clipboardRead" or "clipboardWrite" or "clipboardRevision" or "clipboardSyncCancel" ||
                (action == "chooseFolder" && purpose == "environmentStorage");
        }
        return true;
    }
}
