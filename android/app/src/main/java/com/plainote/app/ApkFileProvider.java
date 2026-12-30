package com.plainote.app;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.database.Cursor;
import android.database.MatrixCursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;
import android.provider.OpenableColumns;

import java.io.File;
import java.io.FileNotFoundException;

/**
 * Minimal zero-dependency ContentProvider that serves ONLY <cacheDir>/update.apk
 * for Android in-app overwrite updates.
 */
public class ApkFileProvider extends ContentProvider {
    public static final String AUTHORITY = "com.plainote.app.apkprovider";

    @Override
    public boolean onCreate() {
        return true;
    }

    private File resolveApk(Uri uri) throws FileNotFoundException {
        if (getContext() == null || uri == null || !"/update.apk".equals(uri.getPath())) {
            throw new FileNotFoundException("Unsupported URI: " + uri);
        }
        File f = new File(getContext().getCacheDir(), "update.apk");
        if (!f.exists()) {
            throw new FileNotFoundException("update.apk not found");
        }
        return f;
    }

    @Override
    public ParcelFileDescriptor openFile(Uri uri, String mode) throws FileNotFoundException {
        File f = resolveApk(uri);
        return ParcelFileDescriptor.open(f, ParcelFileDescriptor.MODE_READ_ONLY);
    }

    @Override
    public String getType(Uri uri) {
        return "application/vnd.android.package-archive";
    }

    @Override
    public Cursor query(Uri uri, String[] projection, String selection, String[] selectionArgs, String sortOrder) {
        try {
            File f = resolveApk(uri);
            String[] cols = new String[]{OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE};
            MatrixCursor mc = new MatrixCursor(cols, 1);
            mc.addRow(new Object[]{"Plainote-update.apk", f.length()});
            return mc;
        } catch (FileNotFoundException e) {
            return null;
        }
    }

    @Override
    public Uri insert(Uri uri, ContentValues values) { return null; }

    @Override
    public int delete(Uri uri, String selection, String[] selectionArgs) { return 0; }

    @Override
    public int update(Uri uri, ContentValues values, String selection, String[] selectionArgs) { return 0; }
}
