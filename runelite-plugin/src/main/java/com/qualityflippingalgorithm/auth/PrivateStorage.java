package com.qualityflippingalgorithm.auth;

import java.io.IOException;
import java.nio.file.FileSystem;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.nio.file.attribute.AclEntry;
import java.nio.file.attribute.AclEntryFlag;
import java.nio.file.attribute.AclEntryPermission;
import java.nio.file.attribute.AclEntryType;
import java.nio.file.attribute.AclFileAttributeView;
import java.nio.file.attribute.BasicFileAttributes;
import java.nio.file.attribute.FileAttribute;
import java.nio.file.attribute.PosixFileAttributeView;
import java.nio.file.attribute.PosixFileAttributes;
import java.nio.file.attribute.PosixFilePermission;
import java.nio.file.attribute.PosixFilePermissions;
import java.nio.file.attribute.UserPrincipal;
import java.nio.file.attribute.UserPrincipalLookupService;
import java.util.ArrayList;
import java.util.Collections;
import java.util.EnumSet;
import java.util.List;
import java.util.Set;

/**
 * How this platform keeps the saved-connection directory and its files
 * private to the operating-system user running RuneLite: POSIX {@code 0700}
 * directories and {@code 0600} files, or on Windows an ACL that allows only
 * that user (and the system's own administrative principals). Everything is
 * created private, never created and then tightened, and anything found with
 * another owner, wider permissions or a symbolic link is refused rather than
 * repaired. A file system offering neither model is unsupported: the caller
 * reports it instead of writing a secret it cannot protect.
 */
abstract class PrivateStorage
{
	private static final LinkOption[] NO_FOLLOW = {LinkOption.NOFOLLOW_LINKS};

	/** Chooses the model for the file system holding {@code directory}'s parent. */
	static PrivateStorage forFileSystem(FileSystem fileSystem) throws ConnectionStore.StoreException
	{
		Set<String> views = fileSystem.supportedFileAttributeViews();
		UserPrincipal user = currentUser(fileSystem.getUserPrincipalLookupService());
		if (views.contains("posix"))
		{
			return new Posix(user);
		}
		if (views.contains("acl"))
		{
			return new Acl(user, trustedWindowsPrincipals(fileSystem.getUserPrincipalLookupService()));
		}
		throw new ConnectionStore.StoreException(ConnectionStore.Failure.UNSUPPORTED);
	}

	private static UserPrincipal currentUser(UserPrincipalLookupService lookup) throws ConnectionStore.StoreException
	{
		try
		{
			return lookup.lookupPrincipalByName(System.getProperty("user.name"));
		}
		catch (IOException | UnsupportedOperationException | SecurityException e)
		{
			throw new ConnectionStore.StoreException(ConnectionStore.Failure.UNSUPPORTED);
		}
	}

	abstract FileAttribute<?> directoryAttribute();

	abstract FileAttribute<?> fileAttribute();

	/** Refuses a directory that is a link, owned by someone else, or open to anyone else. */
	abstract void checkDirectory(Path directory) throws IOException, ConnectionStore.StoreException;

	/** Refuses a file that is a link, not a regular file, owned by someone else, or open to anyone else. */
	abstract void checkFile(Path file) throws IOException, ConnectionStore.StoreException;

	private static ConnectionStore.StoreException insecure()
	{
		return new ConnectionStore.StoreException(ConnectionStore.Failure.INSECURE);
	}

	static final class Posix extends PrivateStorage
	{
		private static final Set<PosixFilePermission> DIRECTORY =
			EnumSet.of(PosixFilePermission.OWNER_READ, PosixFilePermission.OWNER_WRITE, PosixFilePermission.OWNER_EXECUTE);
		private static final Set<PosixFilePermission> FILE =
			EnumSet.of(PosixFilePermission.OWNER_READ, PosixFilePermission.OWNER_WRITE);

		private final UserPrincipal user;

		Posix(UserPrincipal user)
		{
			this.user = user;
		}

		@Override
		FileAttribute<?> directoryAttribute()
		{
			return PosixFilePermissions.asFileAttribute(DIRECTORY);
		}

		@Override
		FileAttribute<?> fileAttribute()
		{
			return PosixFilePermissions.asFileAttribute(FILE);
		}

		@Override
		void checkDirectory(Path directory) throws IOException, ConnectionStore.StoreException
		{
			PosixFileAttributes attributes = Files.readAttributes(directory, PosixFileAttributes.class, NO_FOLLOW);
			if (!attributes.isDirectory() || !attributes.owner().equals(user) || !attributes.permissions().equals(DIRECTORY))
			{
				throw insecure();
			}
		}

		@Override
		void checkFile(Path file) throws IOException, ConnectionStore.StoreException
		{
			PosixFileAttributes attributes = Files.readAttributes(file, PosixFileAttributes.class, NO_FOLLOW);
			if (!attributes.isRegularFile() || !attributes.owner().equals(user) || !attributes.permissions().equals(FILE))
			{
				throw insecure();
			}
		}

		@Override
		public String toString()
		{
			return "PrivateStorage.Posix";
		}
	}

	/**
	 * Windows: one explicit ALLOW entry for the user, inherited by what the
	 * directory holds. A file's ACL may also allow SYSTEM and the local
	 * Administrators group, which Windows grants itself and which are not
	 * unrelated users; any other allowed principal is refused.
	 */
	static final class Acl extends PrivateStorage
	{
		private final UserPrincipal user;
		private final List<UserPrincipal> trusted;

		Acl(UserPrincipal user, List<UserPrincipal> trusted)
		{
			this.user = user;
			this.trusted = trusted;
		}

		@Override
		FileAttribute<?> directoryAttribute()
		{
			return aclAttribute(EnumSet.of(AclEntryFlag.FILE_INHERIT, AclEntryFlag.DIRECTORY_INHERIT));
		}

		@Override
		FileAttribute<?> fileAttribute()
		{
			return aclAttribute(EnumSet.noneOf(AclEntryFlag.class));
		}

		private FileAttribute<List<AclEntry>> aclAttribute(Set<AclEntryFlag> flags)
		{
			List<AclEntry> entries = Collections.singletonList(AclEntry.newBuilder()
				.setType(AclEntryType.ALLOW)
				.setPrincipal(user)
				.setPermissions(EnumSet.allOf(AclEntryPermission.class))
				.setFlags(flags)
				.build());
			return new FileAttribute<List<AclEntry>>()
			{
				@Override
				public String name()
				{
					return "acl:acl";
				}

				@Override
				public List<AclEntry> value()
				{
					return entries;
				}
			};
		}

		@Override
		void checkDirectory(Path directory) throws IOException, ConnectionStore.StoreException
		{
			check(directory, true);
		}

		@Override
		void checkFile(Path file) throws IOException, ConnectionStore.StoreException
		{
			check(file, false);
		}

		private void check(Path path, boolean directory) throws IOException, ConnectionStore.StoreException
		{
			BasicFileAttributes basic = Files.readAttributes(path, BasicFileAttributes.class, NO_FOLLOW);
			if (basic.isSymbolicLink() || basic.isOther() || (directory ? !basic.isDirectory() : !basic.isRegularFile()))
			{
				throw insecure();
			}
			AclFileAttributeView view = Files.getFileAttributeView(path, AclFileAttributeView.class, NO_FOLLOW);
			if (view == null)
			{
				throw new ConnectionStore.StoreException(ConnectionStore.Failure.UNSUPPORTED);
			}
			UserPrincipal owner = view.getOwner();
			if (!owner.equals(user) && !trusted.contains(owner))
			{
				throw insecure();
			}
			if (!allowsOnly(view.getAcl(), user, trusted))
			{
				throw insecure();
			}
		}

		@Override
		public String toString()
		{
			return "PrivateStorage.Acl";
		}
	}

	/** True when every ALLOW entry names {@code user} or one of {@code trusted}. */
	static boolean allowsOnly(List<AclEntry> acl, UserPrincipal user, List<UserPrincipal> trusted)
	{
		for (AclEntry entry : acl)
		{
			if (entry.type() == AclEntryType.ALLOW && !entry.principal().equals(user) && !trusted.contains(entry.principal()))
			{
				return false;
			}
		}
		return true;
	}

	private static List<UserPrincipal> trustedWindowsPrincipals(UserPrincipalLookupService lookup)
	{
		List<UserPrincipal> trusted = new ArrayList<>();
		for (String name : new String[]{"NT AUTHORITY\\SYSTEM", "BUILTIN\\Administrators"})
		{
			try
			{
				trusted.add(lookup.lookupPrincipalByName(name));
			}
			catch (IOException | UnsupportedOperationException e)
			{
				// An unknown principal is simply not trusted.
			}
		}
		return trusted;
	}

	/** True when the file system can express the POSIX model; tests use it to skip on Windows. */
	static boolean isPosix(Path path)
	{
		return Files.getFileAttributeView(path, PosixFileAttributeView.class) != null;
	}
}
