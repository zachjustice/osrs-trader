package com.qualityflippingalgorithm.auth;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;
import static org.junit.Assert.fail;

import java.nio.file.FileStore;
import java.nio.file.FileSystem;
import java.nio.file.Path;
import java.nio.file.PathMatcher;
import java.nio.file.WatchService;
import java.nio.file.attribute.AclEntry;
import java.nio.file.attribute.AclEntryFlag;
import java.nio.file.attribute.AclEntryPermission;
import java.nio.file.attribute.AclEntryType;
import java.nio.file.attribute.FileAttribute;
import java.nio.file.attribute.GroupPrincipal;
import java.nio.file.attribute.UserPrincipal;
import java.nio.file.attribute.UserPrincipalLookupService;
import java.nio.file.spi.FileSystemProvider;
import java.util.Arrays;
import java.util.Collections;
import java.util.EnumSet;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import org.junit.Test;

/**
 * Which private-storage model each supported platform gets, and the Windows
 * ACL rules, checked without a Windows file system: POSIX file systems get
 * {@code 0700}/{@code 0600}, ACL-only file systems (Windows NTFS) an ACL that
 * allows only the user, inherited by what the directory holds, and anything
 * else is unsupported rather than written to with weaker permissions.
 * {@code ConnectionStoreTest} checks the POSIX model on a real file system.
 */
public class PrivateStorageTest
{
	private static final UserPrincipal USER = principal("operator");
	private static final UserPrincipal SYSTEM = principal("NT AUTHORITY\\SYSTEM");
	private static final UserPrincipal EVERYONE = principal("Everyone");

	@Test
	public void eachPlatformGetsItsOwnModelAndOthersAreUnsupported() throws Exception
	{
		assertTrue(PrivateStorage.forFileSystem(new Views("basic", "owner", "unix", "posix")) instanceof PrivateStorage.Posix);
		assertTrue("Windows NTFS", PrivateStorage.forFileSystem(new Views("basic", "owner", "dos", "acl", "user"))
			instanceof PrivateStorage.Acl);
		for (Views unsupported : Arrays.asList(new Views("basic"), new Views("basic", "dos", "owner")))
		{
			try
			{
				PrivateStorage.forFileSystem(unsupported);
				fail("expected unsupported for " + unsupported.views);
			}
			catch (ConnectionStore.StoreException e)
			{
				assertEquals(ConnectionStore.Failure.UNSUPPORTED, e.failure());
			}
		}
	}

	@Test
	public void windowsCreatesEverythingWithOneEntryForTheUserOnly()
	{
		PrivateStorage.Acl acl = new PrivateStorage.Acl(USER, Collections.singletonList(SYSTEM));
		List<AclEntry> file = entries(acl.fileAttribute());
		assertEquals(1, file.size());
		assertEquals(AclEntryType.ALLOW, file.get(0).type());
		assertEquals(USER, file.get(0).principal());
		assertEquals(EnumSet.allOf(AclEntryPermission.class), file.get(0).permissions());
		assertTrue(file.get(0).flags().isEmpty());

		List<AclEntry> directory = entries(acl.directoryAttribute());
		assertEquals(1, directory.size());
		assertEquals(USER, directory.get(0).principal());
		assertEquals("what the directory holds inherits it",
			EnumSet.of(AclEntryFlag.FILE_INHERIT, AclEntryFlag.DIRECTORY_INHERIT), directory.get(0).flags());
	}

	@Test
	public void windowsRefusesAnyOtherAllowedPrincipal()
	{
		List<UserPrincipal> trusted = Collections.singletonList(SYSTEM);
		assertTrue(PrivateStorage.allowsOnly(Collections.singletonList(allow(USER)), USER, trusted));
		assertTrue("the system's own principal is not an unrelated user",
			PrivateStorage.allowsOnly(Arrays.asList(allow(USER), allow(SYSTEM)), USER, trusted));
		assertTrue("a DENY entry grants nothing",
			PrivateStorage.allowsOnly(Arrays.asList(allow(USER), entry(AclEntryType.DENY, EVERYONE)), USER, trusted));
		assertFalse(PrivateStorage.allowsOnly(Arrays.asList(allow(USER), allow(EVERYONE)), USER, trusted));
		assertFalse(PrivateStorage.allowsOnly(Collections.singletonList(allow(SYSTEM)), USER, Collections.emptyList()));
	}

	@SuppressWarnings("unchecked")
	private static List<AclEntry> entries(FileAttribute<?> attribute)
	{
		assertEquals("acl:acl", attribute.name());
		return (List<AclEntry>) attribute.value();
	}

	private static AclEntry allow(UserPrincipal who)
	{
		return entry(AclEntryType.ALLOW, who);
	}

	private static AclEntry entry(AclEntryType type, UserPrincipal who)
	{
		return AclEntry.newBuilder().setType(type).setPrincipal(who)
			.setPermissions(EnumSet.of(AclEntryPermission.READ_DATA)).build();
	}

	private static UserPrincipal principal(String name)
	{
		return new UserPrincipal()
		{
			@Override
			public String getName()
			{
				return name;
			}

			@Override
			public boolean equals(Object other)
			{
				return other instanceof UserPrincipal && ((UserPrincipal) other).getName().equals(name);
			}

			@Override
			public int hashCode()
			{
				return name.hashCode();
			}
		};
	}

	/** A file system that only reports its attribute views and looks principals up by name. */
	private static final class Views extends FileSystem
	{
		final Set<String> views;

		Views(String... views)
		{
			this.views = new HashSet<>(Arrays.asList(views));
		}

		@Override
		public Set<String> supportedFileAttributeViews()
		{
			return views;
		}

		@Override
		public UserPrincipalLookupService getUserPrincipalLookupService()
		{
			return new UserPrincipalLookupService()
			{
				@Override
				public UserPrincipal lookupPrincipalByName(String name)
				{
					return principal(name);
				}

				@Override
				public GroupPrincipal lookupPrincipalByGroupName(String group)
				{
					throw new UnsupportedOperationException();
				}
			};
		}

		@Override
		public FileSystemProvider provider()
		{
			throw new UnsupportedOperationException();
		}

		@Override
		public void close()
		{
		}

		@Override
		public boolean isOpen()
		{
			return true;
		}

		@Override
		public boolean isReadOnly()
		{
			return false;
		}

		@Override
		public String getSeparator()
		{
			return "/";
		}

		@Override
		public Iterable<Path> getRootDirectories()
		{
			return Collections.emptyList();
		}

		@Override
		public Iterable<FileStore> getFileStores()
		{
			return Collections.emptyList();
		}

		@Override
		public Path getPath(String first, String... more)
		{
			throw new UnsupportedOperationException();
		}

		@Override
		public PathMatcher getPathMatcher(String syntaxAndPattern)
		{
			throw new UnsupportedOperationException();
		}

		@Override
		public WatchService newWatchService()
		{
			throw new UnsupportedOperationException();
		}
	}
}
