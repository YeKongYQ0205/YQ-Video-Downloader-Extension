using System;
using System.Runtime.InteropServices;
using System.Windows;
using Microsoft.Win32;

namespace YQSetup
{
    // 沿用本地组件的 Windows 文件夹选择框。WPF 负责模态窗口的归属和焦点恢复。
    sealed class FolderPicker : CommonDialog
    {
        string initial, selected;

        public static string Choose(Window owner, string initialFolder)
        {
            var picker = new FolderPicker { initial = initialFolder };
            return picker.ShowDialog(owner) == true ? picker.selected : null;
        }

        public override void Reset() { initial = selected = null; }

        protected override bool RunDialog(IntPtr owner)
        {
            const uint pickFolders = 0x20, fileSystem = 0x40, pathMustExist = 0x800;
            const uint noChangeDir = 0x8, noRecent = 0x02000000, fileSystemPath = 0x80058000;
            const int cancelled = unchecked((int)0x800704C7);
            var dialog = (IFileDialog)new FileOpenDialog();
            IShellItem start = null, result = null;
            try
            {
                uint options;
                dialog.GetOptions(out options);
                dialog.SetOptions(options | pickFolders | fileSystem | pathMustExist | noChangeDir | noRecent);
                dialog.SetTitle("选择 YQ 安装文件夹");
                dialog.SetOkButtonLabel("选择文件夹");
                Guid iid = typeof(IShellItem).GUID;
                // 起始目录不可用时让系统选择默认位置，用户仍可浏览其他磁盘。
                if (initial != null && SHCreateItemFromParsingName(initial, IntPtr.Zero, ref iid, out start) >= 0)
                    dialog.SetFolder(start);
                int status = dialog.Show(owner);
                if (status == cancelled) return false;
                Marshal.ThrowExceptionForHR(status);
                dialog.GetResult(out result);
                result.GetDisplayName(fileSystemPath, out selected);
                return true;
            }
            finally
            {
                if (result != null) Marshal.ReleaseComObject(result);
                if (start != null) Marshal.ReleaseComObject(start);
                Marshal.ReleaseComObject(dialog);
            }
        }

        [DllImport("shell32.dll", CharSet = CharSet.Unicode, ExactSpelling = true)]
        static extern int SHCreateItemFromParsingName(string path, IntPtr context, ref Guid iid, out IShellItem item);

        [ComImport, Guid("DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7")]
        class FileOpenDialog { }

        // 按 ShObjIdl.h 声明用到的接口前缀，保留未调用方法的槽位。
        [ComImport, Guid("42F85136-DB7E-439C-85F1-E4075D135FC8"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
        interface IFileDialog
        {
            [PreserveSig] int Show(IntPtr owner);
            void SetFileTypes(uint count, IntPtr types);
            void SetFileTypeIndex(uint index);
            void GetFileTypeIndex(out uint index);
            void Advise(IntPtr events, out uint cookie);
            void Unadvise(uint cookie);
            void SetOptions(uint options);
            void GetOptions(out uint options);
            void SetDefaultFolder(IShellItem folder);
            [PreserveSig] int SetFolder(IShellItem folder);
            void GetFolder(out IShellItem folder);
            void GetCurrentSelection(out IShellItem item);
            void SetFileName([MarshalAs(UnmanagedType.LPWStr)] string name);
            void GetFileName([MarshalAs(UnmanagedType.LPWStr)] out string name);
            void SetTitle([MarshalAs(UnmanagedType.LPWStr)] string title);
            void SetOkButtonLabel([MarshalAs(UnmanagedType.LPWStr)] string label);
            void SetFileNameLabel([MarshalAs(UnmanagedType.LPWStr)] string label);
            void GetResult(out IShellItem item);
        }

        [ComImport, Guid("43826D1E-E718-42EE-BC55-A1E261C37BFE"), InterfaceType(ComInterfaceType.InterfaceIsIUnknown)]
        interface IShellItem
        {
            void BindToHandler(IntPtr context, ref Guid handler, ref Guid iid, out IntPtr result);
            void GetParent(out IShellItem parent);
            void GetDisplayName(uint format, [MarshalAs(UnmanagedType.LPWStr)] out string name);
        }
    }
}
