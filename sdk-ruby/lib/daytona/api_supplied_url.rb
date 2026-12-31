# frozen_string_literal: true

# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0

require 'uri'

module Daytona
  # Rules for URLs the API returns that the SDK then sends the caller's credential to (a toolbox
  # proxy URL, a build logs URL, the analytics API URL). The TypeScript, Python, Go and Java SDKs
  # apply the same rules.
  module ApiSuppliedUrl
    # Hosts a plain http URL from the API may name whatever the API URL is (as written, case aside).
    LOOPBACK_HOSTS = %w[localhost 127.0.0.1 [::1]].freeze

    REFUSED_TOOLBOX_URL_MESSAGE = 'The toolbox URL the API returned for this sandbox is not a usable https URL; ' \
                                  'plain http is accepted only for a loopback host or when the client\'s API URL ' \
                                  'uses http'
    REFUSED_BUILD_LOGS_URL_MESSAGE = 'The build logs URL the API returned is not a usable https URL; plain http is ' \
                                     'accepted only for a loopback host or when the client\'s API URL uses http'
    REFUSED_ANALYTICS_URL_MESSAGE = 'The analytics API URL the API returned is not a usable https URL; plain http ' \
                                    'is accepted only for a loopback host or when the client\'s API URL uses http'
    REDIRECT_NOT_FOLLOWED_MESSAGE = 'The server answered with a redirect, which the SDK does not follow'

    # Whether the SDK may send a credential to url, checked exactly as given: no ASCII control
    # character, no backslash, no leading or trailing space, a host, and https, or plain http to a
    # loopback host (localhost, 127.0.0.1, [::1], as written, case aside) or when the client's own API URL is
    # plain http.
    #
    # @param url [String, nil]
    # @param api_url [String, nil]
    # @return [Boolean]
    def self.allowed?(url, api_url) # rubocop:disable Metrics/AbcSize, Metrics/CyclomaticComplexity, Metrics/PerceivedComplexity
      return false unless url.is_a?(String)
      # A backslash makes URL parsers disagree on the host, so it is refused anywhere.
      return false if url != url.strip || url.match?(/[\x00-\x1f\x7f]/) || url.include?('\\')

      host = written_host(url)
      return false if host.nil? || parsed_host(url) != host

      scheme = url[/\A([a-z][a-z0-9+.-]*):/i, 1]&.downcase
      return true if scheme == 'https'
      return false unless scheme == 'http'
      return true if LOOPBACK_HOSTS.include?(host)

      api_url.is_a?(String) && api_url.match?(/\Ahttp:/i)
    end

    # The host of url as written, after scheme:// and any userinfo (brackets kept, lowercased),
    # or nil when it has none.
    #
    # @param url [String]
    # @return [String, nil]
    def self.written_host(url)
      authority = url[%r{\A[a-z][a-z0-9+.-]*://([^/?#]*)}i, 1]
      return nil if authority.nil?

      host_port = authority.split('@', -1).last.to_s
      host = host_port.start_with?('[') ? host_port[/\A\[[^\]]*\]/].to_s : host_port.split(':', 2).first.to_s
      host.empty? || host == '[]' ? nil : host.downcase
    end
    private_class_method :written_host

    # The host of url as Ruby's URI parser reads it (brackets kept, lowercased), or nil when it does
    # not parse: the URL is used through that parser, so both readings must agree.
    #
    # @param url [String]
    # @return [String, nil]
    def self.parsed_host(url)
      URI.parse(url).host&.downcase
    rescue URI::InvalidURIError
      nil
    end
    private_class_method :parsed_host

    # @param url [String]
    # @param api_url [String, nil]
    # @param sandbox_id [String, nil] The Sandbox whose build logs these are: it exists by then, so a
    #   refusal names it for the caller to find and delete
    # @return [URI] The follow URI of a build log stream the API returned
    # @raise [Daytona::Sdk::Error] If the URL may not be used; the error names no URL
    def self.build_logs_follow_uri(url, api_url, sandbox_id: nil)
      unless allowed?(url, api_url)
        created = if sandbox_id
                    " Sandbox #{sandbox_id} was created; use daytona.get('#{sandbox_id}') to check on it, " \
                      'and pass the returned Sandbox to daytona.delete() to remove it.'
                  end
        raise Sdk::Error, "#{REFUSED_BUILD_LOGS_URL_MESSAGE}#{created}"
      end

      URI.parse("#{url}?follow=true")
    end

    # @param url [String, nil]
    # @param api_url [String, nil]
    # @return [void]
    # @raise [Daytona::Sdk::Error] If the toolbox URL may not be used; the error names no URL
    def self.ensure_toolbox_url_allowed!(url, api_url)
      raise Sdk::Error, REFUSED_TOOLBOX_URL_MESSAGE unless allowed?(url, api_url)
    end

    # @param url [String, nil]
    # @param api_url [String, nil]
    # @return [void]
    # @raise [Daytona::Sdk::Error] If the analytics API URL may not be used; the error names no URL
    def self.ensure_analytics_url_allowed!(url, api_url)
      raise Sdk::Error, REFUSED_ANALYTICS_URL_MESSAGE unless allowed?(url, api_url)
    end

    # Toolbox client configuration that fails every request, before it is sent, while the toolbox
    # URL it was given may not be used. Every toolbox request, generated or built by hand, reads
    # its URL from #base_url.
    class ToolboxConfiguration < DaytonaToolboxApiClient::Configuration
      # @return [Boolean]
      attr_accessor :toolbox_url_refused

      def base_url(operation = nil)
        raise Sdk::Error, REFUSED_TOOLBOX_URL_MESSAGE if toolbox_url_refused

        super
      end
    end
  end
end
