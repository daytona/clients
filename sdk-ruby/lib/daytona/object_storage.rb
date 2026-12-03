# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

# frozen_string_literal: true

require 'digest'
require 'fileutils'
require 'pathname'
require 'tempfile'
require 'zlib'
require 'aws-sdk-s3'
require_relative 'utils/docker_ignore'

module Daytona
  class ObjectStorage # rubocop:disable Metrics/ClassLength
    # @return [String] The name of the S3 bucket used for object storage
    attr_reader :bucket_name

    # @return [Aws::S3::Client] The S3 client
    attr_reader :s3_client

    # Initialize ObjectStorage with S3-compatible credentials
    #
    # @param endpoint_url [String] The endpoint URL for the object storage service
    # @param aws_access_key_id [String] The access key ID for the object storage service
    # @param aws_secret_access_key [String] The secret access key for the object storage service
    # @param aws_session_token [String] The session token for the object storage service
    # @param bucket_name [String] The name of the bucket to use (defaults to "daytona-volume-builds")
    # @param region [String] Region of the storage backend
    def initialize(endpoint_url:, aws_access_key_id:, aws_secret_access_key:, aws_session_token:, # rubocop:disable Metrics/ParameterLists
                   region:, bucket_name: DEFAULT_BUCKET_NAME)
      @bucket_name = bucket_name
      @s3_client = Aws::S3::Client.new(
        region:,
        endpoint: endpoint_url,
        access_key_id: aws_access_key_id,
        secret_access_key: aws_secret_access_key,
        session_token: aws_session_token,
        **CLIENT_OPTIONS
      )
    end

    # Uploads a file to the object storage service
    #
    # @param path [String] The path to the file to upload
    # @param organization_id [String] The organization ID to use
    # @param archive_base_path [String, nil] The base path to use for the archive
    # @param dockerignore_path [String, nil] The `.dockerignore` of the build context the path belongs
    #   to. Entries it excludes are left out of the archive and its hash.
    # @return [String] The hash of the uploaded file
    # @raise [Errno::ENOENT] If the path does not exist
    # @raise [Sdk::Error] If the `.dockerignore` holds a pattern Docker rejects
    def upload(path, organization_id, archive_base_path = nil, dockerignore_path: nil)
      raise Errno::ENOENT, "Path does not exist: #{path}" unless File.exist?(path)

      dockerignore = Utils::DockerIgnore.load(dockerignore_path)
      return upload_filtered(path, organization_id, archive_base_path, dockerignore) if dockerignore

      path_hash = compute_hash_for_path_md5(path, archive_base_path)
      s3_key = "#{organization_id}/#{path_hash}/context.tar"

      return path_hash if file_exists_in_s3(s3_key)

      upload_as_tar(s3_key, path, archive_base_path)

      path_hash
    end

    # Compute the base path for an archive. Returns normalized path without the root
    # (drive letter or leading slash).
    #
    # @param path_str [String] The path to compute the base path for
    # @return [String] The base path for the given path
    def self.compute_archive_base_path(path_str)
      normalized_path = File.basename(path_str)

      # Remove drive letter for Windows paths (e.g., C:)
      path_without_drive = normalized_path.gsub(/^[A-Za-z]:/, '')

      # Remove leading separators (both / and \)
      path_without_drive.gsub(%r{^[/\\]+}, '')
    end

    private

    # Computes the MD5 hash for a given path
    #
    # @param path_str [String] The path to compute the hash for
    # @param archive_base_path [String, nil] The base path to use for the archive
    # @return [String] The MD5 hash for the given path
    def compute_hash_for_path_md5(path_str, archive_base_path = nil) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/MethodLength, Metrics/PerceivedComplexity
      md5_hasher = Digest::MD5.new
      abs_path_str = File.expand_path(path_str)

      archive_base_path = self.class.compute_archive_base_path(path_str) if archive_base_path.nil?
      md5_hasher.update(archive_base_path)

      if File.file?(abs_path_str)
        File.open(abs_path_str, 'rb') do |f|
          while (chunk = f.read(8192))
            md5_hasher.update(chunk)
          end
        end
      else
        Dir.glob(File.join(abs_path_str, '**', '*')).each do |file_path|
          next unless File.file?(file_path)

          rel_path = Pathname.new(file_path).relative_path_from(Pathname.new(abs_path_str)).to_s

          md5_hasher.update(rel_path)

          File.open(file_path, 'rb') do |f|
            while (chunk = f.read(8192))
              md5_hasher.update(chunk)
            end
          end
        end

        # Handle empty directories
        Dir
          .glob(File.join(abs_path_str, '**', '*'))
          .select { |path| File.directory?(path) && Dir.empty?(path) }
          .each do |empty_dir|
            rel_dir = Pathname.new(empty_dir).relative_path_from(Pathname.new(abs_path_str)).to_s
            md5_hasher.update(rel_dir)
        end
      end

      md5_hasher.hexdigest
    end

    # Checks whether a specific object exists at the given path
    #
    # @param file_path [String] Full object path, e.g. "org/abcd123/context.tar"
    # @return [Boolean] True if the object exists, False otherwise
    def file_exists_in_s3(file_path)
      s3_client.head_object(bucket: bucket_name, key: file_path)
      true
    rescue Aws::S3::Errors::NotFound
      false
    rescue StandardError => e
      Sdk.logger.debug("Error checking file existence: #{e.message}")
      false
    end

    # Uploads a file to the object storage service as a tar
    #
    # @param s3_key [String] The key to upload the file to
    # @param source_path [String] The path to the file to upload
    # @param archive_base_path [String, nil] The base path to use for the archive
    def upload_as_tar(s3_key, source_path, archive_base_path = nil) # rubocop:disable Metrics/MethodLength
      source_path = File.expand_path(source_path)

      self.class.compute_archive_base_path(source_path) if archive_base_path.nil?

      temp_file = Tempfile.new(['context', '.tar'])
      archive_path = temp_file.path

      begin
        # `--` ends option processing, so a name beginning with `-` is archived as the file
        # it is rather than read as a tar option. Passing argv without a shell does not
        # prevent that: tar parses its own operands.
        unless system('tar', '-cf', archive_path, '-C', File.dirname(source_path), '--',
                      File.basename(source_path))
          raise Sdk::Error, "Failed to create tar archive for #{source_path}"
        end

        Aws::S3::TransferManager.new(client: s3_client)
                                .upload_file(archive_path, bucket: bucket_name, key: s3_key, **UPLOAD_OPTIONS)
      ensure
        temp_file.close
        temp_file.unlink
      end
    end

    # Uploads the entries of a path that the `.dockerignore` rules keep
    #
    # @param path [String] The path to upload
    # @param organization_id [String] The organization ID to use
    # @param archive_base_path [String, nil] The base path to use for the archive
    # @param dockerignore [Utils::DockerIgnore] The rules whose exclusions to leave out
    # @return [String] The hash of the uploaded entries
    def upload_filtered(path, organization_id, archive_base_path, dockerignore)
      archive_base_path = self.class.compute_archive_base_path(path) if archive_base_path.nil?
      root, name = archive_root(path, archive_base_path)
      entries = dockerignore.context_entries(path, name)
      path_hash = compute_hash_for_entries_md5(entries, archive_base_path)
      s3_key = "#{organization_id}/#{path_hash}/context.tar"

      upload_entries_as_tar(s3_key, root, entries) unless file_exists_in_s3(s3_key)

      path_hash
    end

    # The directory to archive from and the name to archive a source under, so that the source is
    # stored where the Dockerfile refers to it: at `archive_base_path`, as in the other SDKs. When
    # the source path does not end with that name, or it climbs out with `..`, the source keeps
    # its own name.
    #
    # @param path [String] The path to upload
    # @param archive_base_path [String] The base path to use for the archive
    # @return [Array(String, String)] The directory and the name of the source within it
    def archive_root(path, archive_base_path)
      name = archive_base_path.sub(%r{\A/+}, '')
      name = '.' if name.empty?
      unless name.split('/').include?('..')
        return ['.', name] if path == name
        return [path.delete_suffix(name), name] if path.end_with?("/#{name}")
      end

      expanded = File.expand_path(path)
      [File.dirname(expanded), File.basename(expanded)]
    end

    # Computes the MD5 hash of exactly the entries `upload_entries_as_tar` archives
    #
    # @param entries [Array<Array(String, String)>] The local path and archive name of each entry
    # @param archive_base_path [String] The base path to use for the archive
    # @return [String] The MD5 hash
    def compute_hash_for_entries_md5(entries, archive_base_path) # rubocop:disable Metrics/MethodLength
      md5_hasher = Digest::MD5.new
      md5_hasher.update(archive_base_path)
      entries.each do |local_path, name|
        if File.symlink?(local_path)
          md5_hasher.update("l\0#{name}\0#{File.readlink(local_path)}\0")
        elsif File.directory?(local_path)
          md5_hasher.update("d\0#{name}\0")
        else
          md5_hasher.update("f\0#{name}\0#{File.size(local_path)}\0")
          md5_hasher.file(local_path)
        end
      end
      md5_hasher.hexdigest
    end

    # Uploads the given entries as a tar, without recursing into directories
    #
    # @param s3_key [String] The key to upload the archive to
    # @param root [String] The directory the entry names are relative to
    # @param entries [Array<Array(String, String)>] The local path and archive name of each entry
    def upload_entries_as_tar(s3_key, root, entries) # rubocop:disable Metrics/AbcSize, Metrics/MethodLength
      temp_file = Tempfile.new(['context', '.tar'])
      list_file = Tempfile.new(['context', '.list'])

      begin
        # NUL-separated names are read verbatim, so a name beginning with `-` is never an option.
        list_file.binmode
        list_file.write(entries.map { |_local_path, name| "#{name}\0" }.join)
        list_file.close
        unless system('tar', '-cf', temp_file.path, '-C', root, '--no-recursion', '--null', '-T', list_file.path)
          raise Sdk::Error, "Failed to create tar archive for #{root}"
        end

        Aws::S3::TransferManager.new(client: s3_client)
                                .upload_file(temp_file.path, bucket: bucket_name, key: s3_key, **UPLOAD_OPTIONS)
      ensure
        list_file.close!
        temp_file.close
        temp_file.unlink
      end
    end

    DEFAULT_BUCKET_NAME = 'daytona-volume-builds'

    # multipart_threshold is also the part size floor: S3 rejects any part but the
    # last below 5 MiB, and uploading in parts means a slow or unstable connection
    # only ever has to carry 5 MiB per request instead of the whole context.
    UPLOAD_OPTIONS = {
      multipart_threshold: 5 * 1024 * 1024,
      thread_count: 4,
      content_type: 'application/x-tar'
    }.freeze

    CLIENT_OPTIONS = { http_open_timeout: 15, http_read_timeout: 120, retry_limit: 3 }.freeze

    private_constant :DEFAULT_BUCKET_NAME, :UPLOAD_OPTIONS, :CLIENT_OPTIONS
  end
end
